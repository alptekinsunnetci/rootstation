package srt

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"io"
	"net/netip"
	"slices"
	"sync"
	"time"
)

const (
	maxStreamID = 512
	maxLatency  = 8 * time.Second
	minLatency  = time.Second      // costs nothing while nothing is lost
	askTime     = 10 * time.Second // for the answer to a request
)

// Config of a Listener.
type Config struct {
	// Send transmits one datagram. It must not block for long, and must not keep b.
	Send func(to netip.AddrPort, b []byte)
	// Handle gets every encoder with a complete handshake, in a goroutine of
	// its own. It has to call Accept or Refuse.
	Handle func(*Request)
	// Max limits the connections and requests together.
	Max int
}

type peerKey struct {
	from netip.AddrPort
	id   uint32
}

// Listener takes datagrams from any number of encoders.
type Listener struct {
	cfg     Config
	secret  [32]byte
	started time.Time

	mu     sync.Mutex
	conns  map[uint32]*Conn     // by our id
	peers  map[peerKey]*Conn    // by theirs
	asking map[peerKey]struct{} // not decided yet
	closed bool
	done   chan struct{}
}

func Listen(cfg Config) *Listener {
	l := &Listener{cfg: cfg, started: time.Now(), conns: map[uint32]*Conn{}, peers: map[peerKey]*Conn{}, asking: map[peerKey]struct{}{}, done: make(chan struct{})}
	rand.Read(l.secret[:])
	go l.run()
	return l
}

// Close ends all connections.
func (l *Listener) Close() {
	l.mu.Lock()
	if l.closed {
		l.mu.Unlock()
		return
	}
	l.closed = true
	close(l.done)
	list := l.list()
	l.mu.Unlock()
	for _, c := range list {
		c.Close()
	}
}

func (l *Listener) list() (out []*Conn) {
	for _, c := range l.conns {
		out = append(out, c)
	}
	return
}

func (l *Listener) run() {
	t := time.NewTicker(ackEvery)
	defer t.Stop()
	for {
		select {
		case <-l.done:
			return
		case <-t.C:
			l.mu.Lock()
			list := l.list()
			l.mu.Unlock()
			for _, c := range list {
				c.tick(time.Now())
			}
		}
	}
}

func (l *Listener) time(now time.Time) uint32 { return uint32(now.Sub(l.started).Microseconds()) }

func (l *Listener) send(to netip.AddrPort, b []byte) { l.cfg.Send(to, b) }

func (l *Listener) forget(c *Conn) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.conns[c.id] == c {
		delete(l.conns, c.id)
		delete(l.peers, peerKey{c.to, c.peer})
	}
}

// Owns reports whether a datagram belongs to a running connection. Nobody but
// its encoder knows the number of a connection.
func (l *Listener) Owns(from netip.AddrPort, b []byte) bool {
	if len(b) < headerSize {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	c := l.conns[be.Uint32(b[12:])]
	return c != nil && c.to == from
}

// Packet takes one datagram. from is where answers go. client is the encoder,
// and server the address that it has reached: they are only passed on.
// The caller may use b again afterwards.
func (l *Listener) Packet(from, client, server netip.AddrPort, b []byte) {
	if len(b) < headerSize || len(b) > maxPacket {
		return
	}
	if id := be.Uint32(b[12:]); id != 0 {
		l.mu.Lock()
		c := l.conns[id]
		l.mu.Unlock()
		if c != nil && c.to == from {
			c.packet(b, time.Now())
		}
		return
	}
	if be.Uint32(b) != 1<<31|typeHandshake<<16 {
		return
	}
	h, err := parseHandshake(b[headerSize:])
	if err != nil || h.id == 0 {
		return
	}
	switch h.kind {
	case induction: // the cookie proves that the address is real; nothing is kept
		a := *h
		a.version, a.encryption, a.field, a.cookie = 5, 0, magic, l.cookie(from, 0)
		a.mtu, a.flow = maxPacket, window
		l.answer(from, h.id, &a)
	case conclusion:
		if h.cookie == l.cookie(from, 0) || h.cookie == l.cookie(from, 1) {
			l.conclude(from, client, server, h)
		}
	}
}

func (l *Listener) answer(to netip.AddrPort, peer uint32, h *handshake) []byte {
	b := h.append(controlPacket(typeHandshake, 0, 0, l.time(time.Now()), peer))
	l.send(to, b)
	return b
}

func (l *Listener) cookie(from netip.AddrPort, ago int64) uint32 {
	m := hmac.New(sha256.New, l.secret[:])
	b, _ := from.MarshalBinary()
	m.Write(be.AppendUint64(b, uint64(time.Now().Unix()/60-ago)))
	return be.Uint32(m.Sum(nil)) | 1
}

func (l *Listener) conclude(from, client, server netip.AddrPort, h *handshake) {
	key := peerKey{from, h.id}
	l.mu.Lock()
	c := l.peers[key]
	_, asked := l.asking[key]
	full := len(l.conns)+len(l.asking) >= l.cfg.Max
	if c == nil && !asked && !full && !l.closed {
		l.asking[key] = struct{}{}
	}
	closed := l.closed
	l.mu.Unlock()
	if c != nil { // our answer was lost
		l.send(from, c.answer)
		return
	}
	if asked || closed {
		return
	}
	r := &Request{Client: client, Server: server, l: l, from: from, h: h}
	if full {
		r.refuse(RejectResource)
		return
	}
	if why := r.check(); why != 0 {
		r.Refuse(why)
		return
	}
	go l.cfg.Handle(r)
}

// Request is an encoder that wants to send.
type Request struct {
	StreamID       string
	Client, Server netip.AddrPort

	l       *Listener
	from    netip.AddrPort
	h       *handshake
	km      []byte
	latency time.Duration
	once    sync.Once
}

// check reads what the encoder wants. Whatever is kept must be copied.
func (r *Request) check() uint32 {
	h := r.h
	hs := h.find(extHSReq)
	if h.version != 5 || len(hs) < 12 || be.Uint32(hs) < minVersion {
		return RejectVersion
	}
	flags := be.Uint32(hs[4:])
	if flags&flagTSBPDSnd == 0 || flags&flagStream != 0 {
		return RejectMessageAPI // a file, not a live stream
	}
	if c := h.find(extCongestion); c != nil && text(c) != "live" {
		return RejectCongestion
	}
	if h.find(extFilter) != nil {
		return RejectFilter
	}
	if h.find(extGroup) != nil {
		return RejectGroup
	}
	sid := h.find(extStreamID)
	if len(sid) > maxStreamID {
		return RejectNotFound
	}
	r.StreamID = text(sid)
	r.latency = min(max(time.Duration(be.Uint16(hs[10:]))*time.Millisecond, minLatency), maxLatency)
	r.km = slices.Clone(h.find(extKMReq))
	h.ext = nil
	return 0
}

// Encrypted reports whether the encoder uses a passphrase.
func (r *Request) Encrypted() bool { return len(r.km) > 0 }

// Refuse sends the encoder away.
func (r *Request) Refuse(reason uint32) {
	r.once.Do(func() {
		r.refuse(reason)
		r.l.mu.Lock()
		delete(r.l.asking, peerKey{r.from, r.h.id})
		r.l.mu.Unlock()
	})
}

func (r *Request) refuse(reason uint32) {
	h := *r.h
	h.ext, h.encryption, h.field, h.kind, h.version = nil, 0, 0, reason, 5
	r.l.answer(r.from, r.h.id, &h)
}

// Right reports whether the encoder uses this passphrase.
func (r *Request) Right(passphrase string) bool {
	_, err := readKeys(r.km, passphrase)
	return err == nil
}

// Accept starts the stream. The passphrase must be right.
func (r *Request) Accept(passphrase string) (c *Conn, err error) {
	k, err := readKeys(r.km, passphrase)
	if err != nil {
		r.Refuse(RejectSecret)
		return nil, err
	}
	err = io.ErrClosedPipe
	r.once.Do(func() { c, err = r.accept(k, passphrase), nil })
	if c == nil && err == nil {
		err = io.ErrClosedPipe
	}
	return
}

func (r *Request) accept(k *keys, passphrase string) *Conn {
	now, l := time.Now(), r.l
	isn := r.h.isn & seqMask
	c := &Conn{StreamID: r.StreamID, l: l, to: r.from, peer: r.h.id, latency: r.latency, pass: passphrase, keys: k, kmLast: r.km,
		next: isn, top: isn, acked: isn, ackDone: true, wait: map[uint32][]byte{}, more: make(chan struct{}), heard: now, sent: now, rateAt: now, rtt: 100 * time.Millisecond, rttVar: 50 * time.Millisecond}
	key := peerKey{r.from, r.h.id}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.asking, key)
	if l.closed {
		return nil
	}
	for c.id == 0 || l.conns[c.id] != nil {
		var b [4]byte
		rand.Read(b[:])
		c.id = be.Uint32(b[:]) & 0x3FFFFFFF
	}
	ms := uint32(r.latency.Milliseconds())
	hs := be.AppendUint32(nil, ourVersion)
	hs = be.AppendUint32(hs, flagTSBPDSnd|flagTSBPDRcv|flagCrypt|flagTooLateDrop|flagPeriodicNAK|flagRexmit)
	hs = be.AppendUint32(hs, ms<<16)
	h := *r.h
	h.id, h.mtu, h.flow, h.field, h.kind = c.id, min(max(r.h.mtu, 200), maxPacket), window, 3, conclusion
	h.ext = []extension{{extHSRsp, hs}, {extKMRsp, r.km}}
	c.answer = l.answer(c.to, c.peer, &h)
	l.conns[c.id], l.peers[key] = c, c
	return c
}
