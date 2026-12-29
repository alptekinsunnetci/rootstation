package engine

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/geo"
	"rootstation.com/broadcast-server/internal/stream"
)

const (
	icyInterval  = 16000
	maxBatch     = 64 << 10 // bytes collected for one write
	tlsRecordMax = 16 << 10
)

var zeroBlock = []byte{0}

// listenerConn is one connected player. It holds no audio, only its position.
type listenerConn struct {
	id    string
	conn  *hijacked
	mount *mount
	prog  *stream.Program
	reader
	meta    int // bytes between metadata blocks, 0 if not requested
	left    int // bytes until the next block
	title   *stream.Title
	bytes   atomic.Int64
	skipped atomic.Int64
	started time.Time
	agent   string
	where   geo.Place
	access  events.Access
	kick    chan struct{}
	kicked  sync.Once
	reason  atomic.Pointer[string]
}

func (l *listenerConn) Kick(reason string) {
	l.kicked.Do(func() {
		l.reason.Store(&reason)
		close(l.kick)
		l.conn.Close()
	})
}

// admit counts a new listener against all limits. The returned function undoes it.
func (e *Engine) admit(ip netip.Addr, m *mount) (release func(), err error) {
	snap := e.snap.Load()
	sc, mc := m.station.cfg.Load(), m.cfg.Load()
	key := auth.Key(ip)
	total := e.metrics.listeners.Add(1)
	inStation := m.station.listeners.Add(1)
	e.ipMu.Lock()
	e.ips[key]++
	perIP := e.ips[key]
	e.ipMu.Unlock()
	release = func() {
		e.metrics.listeners.Add(-1)
		m.station.listeners.Add(-1)
		e.ipMu.Lock()
		if e.ips[key]--; e.ips[key] <= 0 {
			delete(e.ips, key)
		}
		e.ipMu.Unlock()
	}
	over := func(n int64, limit int) bool { return limit > 0 && n > int64(limit) }
	switch {
	case sc.NoNewListeners:
		err = errors.New("traffic quota is used up")
	case over(total, snap.Limits.MaxListeners):
		err = errors.New("server is full")
	case over(inStation+m.station.remote.Load()+m.station.elsewhere.Load(), sc.MaxListeners):
		err = errors.New("station is full")
	case over(int64(m.totalListeners())+1, mc.MaxListeners):
		err = errors.New("mount is full")
	case over(int64(perIP), snap.Limits.MaxListenersPerIP):
		err = errors.New("too many connections from this address")
	}
	if err != nil {
		release()
	}
	return release, err
}

func (e *Engine) handleListener(w *recorder, r *http.Request, m *mount) {
	w.access.Service, w.access.Station, w.access.Mount = events.ServiceIcecast, m.station.id, m.name
	e.wake(r.Context(), m)
	p := m.Program()
	if p == nil || p.Ring.Head() == 0 {
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "stream is offline", http.StatusNotFound)
		return
	}
	meta := 0
	if r.Header.Get("Icy-MetaData") == "1" && !p.Format.Codec.InOgg() { // Ogg has titles of its own
		meta = icyInterval
	}
	head := e.listenerHeader(m, p, meta)
	if r.Method == http.MethodHead {
		for _, kv := range head {
			w.Header()[kv[0]] = []string{kv[1]}
		}
		w.WriteHeader(http.StatusOK)
		return
	}
	if e.redirect(w, r, m) {
		return
	}
	release, err := e.admit(e.clientAddr(r).Addr(), m)
	if err != nil {
		e.metrics.rejected.Add(1)
		w.Header().Set("Retry-After", "30")
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	if !e.track() {
		release()
		http.Error(w, "the server is stopping", http.StatusServiceUnavailable)
		return
	}
	c, _, err := e.hijack(w)
	if err != nil {
		release()
		e.conns.Done()
		http.Error(w, "cannot take over connection", http.StatusInternalServerError)
		return
	}
	w.hijacked = true
	l := &listenerConn{
		id: newID(), conn: c, mount: m, prog: p, meta: meta, left: meta,
		reader: reader{next: m.start(p.Ring)}, started: time.Now(),
		agent: stream.CleanText(r.UserAgent(), 256), where: e.geo.Lookup(e.clientAddr(r).Addr()), access: *w.access, kick: make(chan struct{}),
	}
	proto := "HTTP/1.1"
	if !r.ProtoAtLeast(1, 1) {
		proto = "HTTP/1.0"
	}
	var b strings.Builder
	b.WriteString(proto + " 200 OK\r\nConnection: close\r\nServer: " + serverHeader + "\r\nAccess-Control-Allow-Origin: *\r\n")
	for _, kv := range head {
		b.WriteString(kv[0] + ": " + kv[1] + "\r\n")
	}
	b.WriteString("\r\n")
	m.mu.Lock()
	m.listeners[l] = struct{}{}
	m.joined++
	m.notePeak()
	m.mu.Unlock()
	// A fresh goroutine lets net/http free its buffers and stack for this connection.
	go func() {
		defer e.conns.Done()
		defer release()
		e.runListener(l, []byte(b.String()))
	}()
}

func (e *Engine) listenerHeader(m *mount, p *stream.Program, meta int) [][2]string {
	sc := m.station.cfg.Load()
	m.mu.Lock()
	info := m.info
	m.mu.Unlock()
	pick := func(a, b string) string { return stream.CleanText(cmpOr(a, b), 256) }
	h := [][2]string{
		{"Content-Type", p.ContentType},
		{"Cache-Control", "no-cache, no-store"},
		{"icy-name", pick(sc.Name, info.Name)},
		{"icy-pub", "0"},
	}
	add := func(k, v string) {
		if v != "" {
			h = append(h, [2]string{k, v})
		}
	}
	add("icy-genre", pick(sc.Genre, info.Genre))
	add("icy-description", pick(sc.Description, info.Description))
	add("icy-url", pick(sc.URL, info.URL))
	if kbps := bitrate(p); kbps > 0 {
		add("icy-br", strconv.Itoa(kbps))
	}
	add("ice-audio-info", fmt.Sprintf("samplerate=%d;channels=%d", p.Format.SampleRate, p.Format.Channels))
	if meta > 0 {
		add("icy-metaint", strconv.Itoa(meta))
	}
	return h
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// bitrate measures the audio that is currently buffered.
func bitrate(p *stream.Program) int {
	var n int
	var d time.Duration
	for seq := p.Ring.StartSeq(5 * time.Second); seq < p.Ring.Head(); seq++ {
		if c, _ := p.Ring.Get(seq); c != nil {
			n += len(c.Data)
			d += c.Dur
		}
	}
	if d <= 0 {
		return 0
	}
	return int(float64(n)*8/1000/d.Seconds() + 0.5)
}

// batch is scratch space for one write. It is pooled, so waiting listeners own none.
type batch struct {
	bufs net.Buffers // full slice, reused
	out  net.Buffers // consumed by WriteTo
	flat []byte
}

var batchPool = sync.Pool{New: func() any { return &batch{bufs: make(net.Buffers, 0, 32)} }}

func (e *Engine) runListener(l *listenerConn, head []byte) {
	e.access.Append(l.access)
	reason := e.pump(l, head)
	if r := l.reason.Load(); r != nil {
		reason = *r
	}
	l.conn.Close()
	m := l.mount
	m.mu.Lock()
	delete(m.listeners, l)
	m.left++
	m.mu.Unlock()
	e.metrics.ended(reason)
	e.recordSession(m, "icecast", l.agent, l.where, l.started, time.Now(), l.bytes.Load(), reason)
	l.access.BytesSent, l.access.Reason = l.bytes.Load(), reason
	e.closeAccess(l.access)
}

// pump sends audio until the listener or the program ends.
func (e *Engine) pump(l *listenerConn, head []byte) string {
	ring := l.prog.Ring
	timeout := e.cfg.WriteTimeout.Duration()
	for {
		wait := ring.Wait()
		if ring.Head() == l.next && head == nil {
			select {
			case <-wait:
			case <-l.prog.Done:
				return l.prog.Reason()
			case <-l.kick:
				return "kicked"
			}
			continue
		}
		b := batchPool.Get().(*batch)
		b.bufs = b.bufs[:0]
		size := 0
		if head != nil {
			b.bufs = append(b.bufs, head)
			head = nil
		}
		for size < maxBatch {
			c, lagged := ring.Get(l.next)
			if lagged {
				// Too slow: continue near the live edge instead of holding anyone up.
				to := l.mount.start(ring)
				n := int64(to - l.next)
				l.skipped.Add(n)
				l.mount.skipped.Add(n)
				e.metrics.skipped.Add(n)
				l.next = to
				continue
			}
			if c == nil {
				break
			}
			for _, h := range l.headOf(c, nil) {
				b.bufs = l.appendData(b.bufs, c, h)
				size += len(h)
			}
			b.bufs = l.appendData(b.bufs, c, c.Data)
			size += len(c.Data)
			l.next++
		}
		n, err := l.write(b, timeout)
		l.bytes.Add(n)
		l.mount.bytesOut.Add(n)
		clear(b.bufs[:cap(b.bufs)]) // do not keep audio alive through the pool
		batchPool.Put(b)
		if err != nil {
			if errors.Is(err, os.ErrDeadlineExceeded) {
				return "write_timeout"
			}
			return "client_gone"
		}
	}
}

// appendData adds references to data, which belongs to c, with metadata blocks
// at the agreed distance.
func (l *listenerConn) appendData(v net.Buffers, c *stream.Chunk, data []byte) net.Buffers {
	if l.meta == 0 {
		return append(v, data)
	}
	for len(data) > 0 {
		if l.left == 0 {
			if c.Title != l.title {
				l.title = c.Title
				v = append(v, c.Title.ICY())
			} else {
				v = append(v, zeroBlock)
			}
			l.left = l.meta
		}
		n := min(l.left, len(data))
		v = append(v, data[:n])
		data = data[n:]
		l.left -= n
	}
	return v
}

// write sends the batch. The time limit restarts whenever bytes got through,
// but one batch may never take longer than three times the limit.
func (l *listenerConn) write(b *batch, timeout time.Duration) (total int64, err error) {
	limit := time.Now().Add(3 * timeout)
	if l.conn.tcp != nil {
		b.out = b.bufs
		for len(b.out) > 0 {
			l.conn.tcp.SetWriteDeadline(time.Now().Add(timeout))
			n, err := b.out.WriteTo(l.conn.tcp)
			total += n
			if err != nil && !(n > 0 && errors.Is(err, os.ErrDeadlineExceeded) && time.Now().Before(limit)) {
				return total, err
			}
		}
		return total, nil
	}
	b.flat = b.flat[:0]
	for _, p := range b.bufs {
		b.flat = append(b.flat, p...)
	}
	for data := b.flat; len(data) > 0; {
		if !time.Now().Before(limit) {
			return total, os.ErrDeadlineExceeded
		}
		// TLS cannot resume after a timeout, so each record gets its own limit.
		l.conn.raw.SetWriteDeadline(time.Now().Add(timeout))
		n, err := l.conn.raw.Write(data[:min(len(data), tlsRecordMax)])
		total += int64(n)
		data = data[n:]
		if err != nil {
			return total, err
		}
	}
	return total, nil
}

// start is where a new listener begins. A burst from the configuration is taken as it is.
func (m *mount) start(r *stream.Ring) uint64 {
	if m.cfg.Load().Burst > 0 {
		return r.StartSeq(m.Options().Burst)
	}
	return r.ListenerSeq(m.Options().Burst)
}
