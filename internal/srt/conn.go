package srt

import (
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

const (
	window      = 8192 // packets that may be on their way or waiting
	maxOut      = 16 << 20
	minNAK      = 20 * time.Millisecond
	ackEvery    = 10 * time.Millisecond
	maxSpans    = 1024
	nakContent  = 300 // words in one packet
	keepAlive   = time.Second
	silenceTime = 5 * time.Second // the peer sends something every second
)

// loss is a gap in the stream.
type loss struct {
	span
	since time.Time // when it was seen
	asked time.Time
	gone  bool // the sender does not have it any more
}

// Conn is one incoming stream.
type Conn struct {
	StreamID string
	l        *Listener
	to       netip.AddrPort // where packets go
	id, peer uint32
	latency  time.Duration
	pass     string
	answer   []byte // to the handshake, if it did not arrive

	received atomic.Int64

	mu      sync.Mutex
	keys    *keys
	kmLast  []byte
	next    uint32            // the first one that has not been passed on
	top     uint32            // the first one that has never been seen
	wait    map[uint32][]byte // behind a gap
	lost    []loss
	out     [][]byte
	size    int // of out
	more    chan struct{}
	err     error
	heard   time.Time
	sent    time.Time
	acked   uint32
	ackDone bool // the peer knows about acked
	ackAt   time.Time
	ackNo   uint32
	acks    [32]struct {
		no uint32
		at time.Time
	}
	rtt, rttVar time.Duration
	packets     int // since rateAt
	bytes       int
	rateAt      time.Time
	rate, speed uint32
	total       int64
	missing     int64
	kmAt        time.Time // when the last key was worked out
	again       int64
}

// Stats describe the line of an encoder.
type Stats struct {
	Packets int64         // received
	Again   int64         // of them, sent once more after a loss
	Lost    int64         // never arrived in time
	RTT     time.Duration // there and back
	Latency time.Duration // how long a lost packet is waited for
}

func (c *Conn) Stats() Stats {
	c.mu.Lock()
	defer c.mu.Unlock()
	return Stats{c.total, c.again, c.missing, c.rtt, c.latency}
}

// Received counts all bytes that came from the encoder.
func (c *Conn) Received() int64 { return c.received.Load() }

// Next waits for the next piece of the stream, at most for the given time.
// After the regular end of the stream it returns io.EOF.
func (c *Conn) Next(limit time.Duration) ([]byte, error) {
	var t *time.Timer
	for {
		c.mu.Lock()
		if len(c.out) > 0 {
			b := c.out[0]
			c.out[0] = nil
			c.out = c.out[1:]
			c.size -= len(b)
			c.mu.Unlock()
			return b, nil
		}
		err, more := c.err, c.more
		c.mu.Unlock()
		if err != nil {
			return nil, err
		}
		if t == nil {
			t = time.NewTimer(limit)
			defer t.Stop()
		}
		select {
		case <-more:
		case <-t.C:
			return nil, os.ErrDeadlineExceeded
		}
	}
}

// Close ends the connection and tells the encoder.
func (c *Conn) Close() error {
	c.mu.Lock()
	if c.err == nil {
		c.control(typeShutdown, 0, 0, make([]byte, 4))
	}
	c.end(net.ErrClosed)
	c.mu.Unlock()
	c.l.forget(c)
	return nil
}

// The following functions are called with c.mu held.

func (c *Conn) end(err error) {
	if c.err == nil {
		c.err = err
		c.wake()
	}
}

func (c *Conn) wake() {
	close(c.more)
	c.more = make(chan struct{})
}

func (c *Conn) control(kind, sub uint16, info uint32, content []byte) {
	c.sent = time.Now()
	c.l.send(c.to, append(controlPacket(kind, sub, info, c.l.time(c.sent), c.peer), content...))
}

func (c *Conn) push(b []byte) {
	if c.size+len(b) > maxOut {
		c.end(io.ErrShortBuffer) // nobody reads
		return
	}
	c.out = append(c.out, b)
	c.size += len(b)
}

// data takes a data packet.
func (c *Conn) data(b []byte, now time.Time) {
	seq, flags := be.Uint32(b), b[4]
	body := b[headerSize:]
	c.total++
	c.packets++
	c.bytes += len(b)
	if flags>>2&1 != 0 {
		c.again++
	}
	d := seqDiff(seq, c.next)
	if d < 0 || d >= window || len(body) == 0 {
		return // too late, or nonsense
	}
	if seqDiff(seq, c.top) >= 0 {
		if n := seqDiff(seq, c.top); n > 0 {
			c.miss(span{c.top, seqAdd(seq, -1)}, now, false)
		}
		c.top = seqAdd(seq, 1)
	} else if !c.found(seq) {
		return // twice
	}
	which := int(flags >> 3 & 3)
	ok := which != 0
	if ok {
		body = slices.Clone(body)
		ok = c.keys.decrypt(body, which, seq)
	}
	if !ok { // counts as arrived: asking for it again would not help
		c.missing++
		body = nil
	}
	c.wait[seq] = body
	c.deliver()
}

// miss notes a gap and asks for it at once.
func (c *Conn) miss(s span, now time.Time, gone bool) {
	x := loss{span: s, since: now, asked: now, gone: gone}
	if len(c.lost) >= maxSpans { // the line is hopeless; do not remember more
		x = c.lost[len(c.lost)-1]
		c.lost = c.lost[:len(c.lost)-1]
		x.to = s.to
	}
	c.lost = append(c.lost, x)
	if !gone {
		c.control(typeNAK, 0, 0, appendSpan(nil, s))
	}
}

// found takes a number out of the gaps.
func (c *Conn) found(seq uint32) bool {
	for i := range c.lost {
		x := &c.lost[i]
		if seqDiff(seq, x.from) < 0 || seqDiff(seq, x.to) > 0 {
			continue
		}
		if _, have := c.wait[seq]; have {
			return false
		}
		switch {
		case x.from == x.to:
			c.lost = slices.Delete(c.lost, i, i+1)
		case seq == x.from:
			x.from = seqAdd(seq, 1)
		case seq == x.to:
			x.to = seqAdd(seq, -1)
		default:
			rest := *x
			rest.from = seqAdd(seq, 1)
			x.to = seqAdd(seq, -1)
			c.lost = slices.Insert(c.lost, i+1, rest)
		}
		return true
	}
	return false
}

// deliver passes on what has no gap in front of it.
func (c *Conn) deliver() {
	any := false
	for c.next != c.top {
		b, ok := c.wait[c.next]
		if !ok {
			break
		}
		delete(c.wait, c.next)
		c.next = seqAdd(c.next, 1)
		if b != nil {
			c.push(b)
			any = true
		}
	}
	if any {
		c.wake()
	}
}

// skip gives up gaps for which the time is over.
func (c *Conn) skip(now time.Time) {
	for len(c.lost) > 0 {
		x := c.lost[0]
		if !x.gone && now.Sub(x.since) < c.latency {
			return
		}
		c.lost = slices.Delete(c.lost, 0, 1)
		for s := x.from; ; s = seqAdd(s, 1) { // after a merge of gaps there may be packets in between
			if _, have := c.wait[s]; have {
				c.deliver()
			}
			if seqDiff(c.next, s) <= 0 {
				c.missing++
				c.next = seqAdd(s, 1)
			}
			if s == x.to {
				break
			}
		}
		c.deliver()
	}
}

// drop is told by the sender that it will not send these packets again.
func (c *Conn) drop(s span, now time.Time) {
	if n := seqDiff(s.to, s.from); n < 0 || n >= window || seqDiff(s.to, c.next) < 0 || seqDiff(s.to, c.next) >= window {
		return
	}
	if seqDiff(s.to, c.top) >= 0 { // some of them have never been seen
		from := c.top
		if seqDiff(s.from, from) > 0 {
			c.miss(span{from, seqAdd(s.from, -1)}, now, false)
			from = s.from
		}
		c.miss(span{from, s.to}, now, true)
		c.top = seqAdd(s.to, 1)
	}
	var list []loss
	for _, x := range c.lost {
		if x.gone || seqDiff(x.to, s.from) < 0 || seqDiff(x.from, s.to) > 0 {
			list = append(list, x)
			continue
		}
		before, in, after := x, x, x
		if seqDiff(x.from, s.from) < 0 {
			before.to = seqAdd(s.from, -1)
			in.from = s.from
			list = append(list, before)
		}
		if seqDiff(x.to, s.to) > 0 {
			in.to = s.to
		}
		in.gone = true
		list = append(list, in)
		if in.to != x.to {
			after.from = seqAdd(s.to, 1)
			list = append(list, after)
		}
	}
	c.lost = list
	c.skip(now)
}

// packet takes any packet that belongs to the connection.
func (c *Conn) packet(b []byte, now time.Time) {
	c.received.Add(int64(len(b)))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	c.heard = now
	if b[0]&0x80 == 0 {
		c.data(b, now)
		return
	}
	body := b[headerSize:]
	switch be.Uint16(b) & 0x7FFF {
	case typeACKACK:
		no := be.Uint32(b[4:])
		if a := &c.acks[no%uint32(len(c.acks))]; a.no == no && !a.at.IsZero() {
			d := now.Sub(a.at)
			c.rttVar = (3*c.rttVar + (c.rtt - d).Abs()) / 4
			c.rtt = (7*c.rtt + d) / 8
			a.at = time.Time{}
			c.ackDone = c.ackDone || no == c.ackNo
		}
	case typeDrop:
		if len(body) >= 8 {
			c.drop(span{be.Uint32(body) & seqMask, be.Uint32(body[4:]) & seqMask}, now)
		}
	case typeShutdown:
		c.skipAll()
		c.end(io.EOF)
	case typeUser:
		if be.Uint16(b[2:]) == extKMReq && len(body) < 200 {
			c.newKeys(body)
		}
	}
}

// skipAll passes on what is there before the end.
func (c *Conn) skipAll() {
	for i := range c.lost {
		c.lost[i].gone = true
	}
	c.skip(time.Now())
}

// newKeys changes the key of a running stream.
func (c *Conn) newKeys(b []byte) {
	if !slices.Equal(b, c.kmLast) {
		// Every key costs some milliseconds, and all encoders and viewers wait
		// meanwhile. Encoders repeat the message until it is answered.
		now := time.Now()
		if now.Sub(c.kmAt) < time.Second {
			return
		}
		c.kmAt = now
		k, err := readKeys(b, c.pass)
		if err != nil {
			return
		}
		if k.salt == c.keys.salt { // only one of the two may be in the message
			if k.even == nil {
				k.even = c.keys.even
			}
			if k.odd == nil {
				k.odd = c.keys.odd
			}
		}
		c.keys, c.kmLast = k, slices.Clone(b)
	}
	c.control(typeUser, extKMRsp, 0, b)
}

// tick does what is due: acknowledge, ask again, give up.
func (c *Conn) tick(now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.err != nil {
		return
	}
	if now.Sub(c.heard) > silenceTime {
		c.skipAll()
		c.end(os.ErrDeadlineExceeded)
		return
	}
	c.skip(now)
	if d := now.Sub(c.rateAt); d >= time.Second {
		c.rate, c.speed = uint32(float64(c.packets)/d.Seconds()), uint32(float64(c.bytes)/d.Seconds())
		c.packets, c.bytes, c.rateAt = 0, 0, now
	}
	if c.next != c.acked || !c.ackDone && now.Sub(c.ackAt) > c.rtt+4*c.rttVar {
		c.acked, c.ackDone, c.ackAt = c.next, false, now
		c.ackNo++
		a := &c.acks[c.ackNo%uint32(len(c.acks))]
		a.no, a.at = c.ackNo, now
		b := make([]byte, 0, 28)
		for _, v := range []uint32{c.next, uint32(c.rtt.Microseconds()), uint32(c.rttVar.Microseconds()), uint32(max(window-len(c.wait), 2)), c.rate, 0, c.speed} {
			b = be.AppendUint32(b, v)
		}
		c.control(typeACK, 0, c.ackNo, b)
	}
	wait := max((c.rtt+4*c.rttVar)/2, minNAK)
	var list []byte
	for i := range c.lost {
		if x := &c.lost[i]; !x.gone && now.Sub(x.asked) >= wait {
			x.asked = now
			if list = appendSpan(list, x.span); len(list) >= 4*nakContent {
				break
			}
		}
	}
	if len(list) > 0 {
		c.control(typeNAK, 0, 0, list)
	}
	if now.Sub(c.sent) >= keepAlive {
		c.control(typeKeepAlive, 0, 0, make([]byte, 4))
	}
}
