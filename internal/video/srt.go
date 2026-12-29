package video

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/srt"
	"rootstation.com/broadcast-server/internal/stream"
	"rootstation.com/broadcast-server/internal/videolink"
)

// SRT names the station openly, so the password must not be part of the name
// as it is with RTMP. Instead encryption is required: an encoder that knows
// the passphrase of the station may send.

const maxSRT = 100

// line is what SRT knows about the way from the encoder.
type line struct {
	RTT     float64 `json:"rtt_ms"`
	Latency int64   `json:"latency_ms"`
	Packets int64   `json:"packets"`
	Again   int64   `json:"repeated"`
	Lost    int64   `json:"lost"`
}

// acceptSRT takes the connection of the engine that carries all datagrams.
func (s *Service) acceptSRT(ln net.Listener) {
	for {
		c, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		s.work.Go(func() { s.carrySRT(c) })
	}
}

func (s *Service) carrySRT(c net.Conn) {
	defer c.Close()
	o := newOutlet(c)
	defer o.close()
	ways := sync.Map{} // peer -> the addresses that belong to it
	l := srt.Listen(srt.Config{Max: maxSRT, Handle: s.handleSRT, Send: func(to netip.AddrPort, p []byte) {
		if w, ok := ways.Load(to); ok {
			d := w.(videolink.Datagram)
			d.Peer, d.Data = to, p
			o.send(d)
		}
	}})
	defer l.Close()
	go func() {
		<-s.ctx.Done()
		time.Sleep(500 * time.Millisecond) // for the farewell
		c.Close()
	}()
	r := videolink.DatagramReader(c)
	seen := 0
	for {
		d, err := videolink.ReadDatagram(r)
		if err != nil {
			return
		}
		if !l.Owns(d.Peer, d.Data) && s.instant.Packet(d, o.send) {
			continue
		}
		if w, ok := ways.Load(d.Peer); !ok || w.(videolink.Datagram).Client != d.Client || w.(videolink.Datagram).Server != d.Server {
			if seen++; seen > 10_000 { // addresses are cheap to invent; those in use come back with the next packet
				ways.Clear()
				seen = 0
			}
			ways.Store(d.Peer, videolink.Datagram{Client: d.Client, Server: d.Server})
		}
		l.Packet(d.Peer, d.Client, d.Server, d.Data)
	}
}

// outlet collects datagrams on their way out and writes many of them at once.
// It waits a moment, because the engine is much faster when it gets all
// packets of a picture together.
type outlet struct {
	c    net.Conn
	wake chan struct{}
	done chan struct{}

	mu  sync.Mutex
	buf []byte
}

const (
	outletSize = 8 << 20 // what does not fit is lost, as on any line
	gather     = time.Millisecond
)

func newOutlet(c net.Conn) *outlet {
	o := &outlet{c: c, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go o.work()
	return o
}

func (o *outlet) close() { close(o.done) }

func (o *outlet) send(d videolink.Datagram) {
	o.mu.Lock()
	if len(o.buf) < outletSize {
		o.buf = videolink.AppendDatagram(o.buf, d)
	}
	o.mu.Unlock()
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (o *outlet) work() {
	var b []byte
	for {
		select {
		case <-o.wake:
			time.Sleep(gather)
		case <-o.done: // the rest, such as farewells
			o.done = nil
		}
		o.mu.Lock()
		b, o.buf = o.buf, b[:0]
		o.mu.Unlock()
		o.c.SetWriteDeadline(time.Now().Add(2 * time.Second))
		if _, err := o.c.Write(b); err != nil {
			o.c.Close() // the engine connects again
			return
		}
		if o.done == nil {
			return
		}
	}
}

// streamID takes the station out of the stream id: just its name, a whole
// stream key, or the form of the SRT project, "#!::r=tv1,m=publish".
func streamID(id string) string {
	if list, ok := strings.CutPrefix(id, "#!::"); ok {
		id = ""
		for x := range strings.SplitSeq(list, ",") {
			if v, ok := strings.CutPrefix(x, "r="); ok {
				id = v
			}
		}
	}
	id, _ = splitKey(id)
	return id
}

func (s *Service) handleSRT(r *srt.Request) {
	id := streamID(r.StreamID)
	a := events.Access{ServerID: s.cfg.ServerID, ID: newID(), Phase: "open", Service: events.ServiceSource, Method: "SRT", URL: "/" + stream.CleanText(id, 60),
		SrcIP: r.Client.Addr().Unmap().String(), SrcPort: r.Client.Port(), DstIP: r.Server.Addr().Unmap().String(), DstPort: r.Server.Port(), Start: time.Now().UTC()}
	pass := ""
	st, code, _ := s.checkEncoder(r.Client.Addr(), id, func(c *config.Station) (bool, error) {
		pass = c.Video.SRTPassphrase
		return pass != "" && r.Encrypted() && r.Right(pass), nil
	})
	if code != "" {
		reject := map[string]uint32{"quota": srt.RejectOverload, "blocked": srt.RejectForbidden, "busy": srt.RejectResource, "wrong_key": srt.RejectSecret}[code]
		if code == "wrong_key" && !r.Encrypted() {
			code, reject = "srt_open", srt.RejectUnsecure
		} else if code == "wrong_key" && st != nil && pass == "" {
			code, reject = "srt_off", srt.RejectForbidden
		} else if code == "wrong_key" {
			code = "wrong_passphrase"
		}
		r.Refuse(reject)
		a.Status, a.Reason = 401, code
		if st != nil {
			a.Station, a.Mount = st.id, Mount
			st.note(code)
		}
		s.logRefused(a)
		return
	}
	c, err := r.Accept(pass)
	if err != nil {
		return
	}
	defer c.Close()
	a.Station, a.Mount = st.id, Mount
	src := &source{id: newID(), conn: c, started: time.Now(), secure: true, via: "srt", srt: c, done: make(chan struct{})}
	if !st.attach(src) {
		return
	}
	if st.cfg.Load().Video.SRTPassphrase != pass { // changed just now, before this encoder could be found
		src.kick("new_key")
	}
	s.serveEncoder(st, src, a, c.Received, func() string { return st.receiveSRT(c, src) })
	if x := c.Stats(); x.Packets > 0 {
		slog.Info("SRT line", "station", st.id, "packets", x.Packets, "repeated", x.Again, "lost", x.Lost, "rtt_ms", x.RTT.Milliseconds())
	}
}

// receiveSRT reads the stream until it ends and returns why.
func (st *station) receiveSRT(c *srt.Conn, src *source) string {
	ts := av.NewTS()
	in := input{st: st, src: src, breaks: st.live.Breaks()}
	last := time.Now() // of a picture
	count := meter{st: st}
	for {
		b, err := c.Next(st.s.cfg.SourceTimeout)
		now := time.Now()
		if !count.note(c.Received(), now) {
			return "bitrate"
		}
		switch {
		case errors.Is(err, io.EOF):
			return "eof"
		case errors.Is(err, os.ErrDeadlineExceeded):
			return "timeout"
		case err != nil:
			return "client_gone"
		}
		err = ts.Write(b, func(p *av.Packet) error {
			if p.Video {
				last = now
			} else if ts.Video == nil {
				return nil
			}
			return in.write(p, ts.Video, ts.Audio, now)
		})
		switch {
		case err != nil:
			return streamProblem(err)
		case now.Sub(last) > 3*st.s.cfg.SourceTimeout:
			return "no_pictures"
		}
	}
}
