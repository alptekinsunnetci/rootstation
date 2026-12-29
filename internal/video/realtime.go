package video

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/realtime"
	"rootstation.com/broadcast-server/internal/transcode"
	"rootstation.com/broadcast-server/internal/videolink"
)

// WebRTC shows the picture of the encoder within a second. It is signalled by
// WHEP: the browser posts an offer and gets the answer. The datagrams share
// the UDP port with SRT. Sessions, limits and records are those of HLS.

const (
	sdpType    = "application/sdp"
	soundIdle  = 30 * time.Second // the sound is converted for so long after the last viewer
	soundQueue = 200              // packets; about four seconds
	soundJobs  = 2                // of one station: one ends while the next begins
)

type instant struct {
	st     *station
	stream *realtime.Stream

	// Only for the writer of the stream.
	run     *soundRun
	retry   time.Time
	watched time.Time

	silent atomic.Bool // the sound cannot be converted
	jobs   atomic.Int32
}

// soundRun is one connection to the transcoder.
type soundRun struct {
	in    chan *av.Packet
	audio *av.Audio
	last  int64
	gone  chan struct{}
}

func (x *instant) on() bool { return x.st.cfg.Load().Video.Realtime }

// feed gets every packet of the stream.
func (x *instant) feed(p *av.Packet, v *av.Video, a *av.Audio) {
	if !x.on() {
		x.stop()
		return
	}
	if p.Video {
		x.stream.Picture(p, v, a != nil && !x.silent.Load())
		return
	}
	now := time.Now()
	if x.stream.Watched() {
		x.watched = now
	}
	r := x.run
	if r != nil {
		select {
		case <-r.gone:
			x.run, r = nil, nil
			x.retry = now.Add(x.st.s.cfg.Retry)
			x.silent.Store(true)
		default:
		}
	}
	if now.Sub(x.watched) > soundIdle {
		x.stop()
		return
	}
	if r != nil && (!a.Same(r.audio) || p.DTS < r.last || p.DTS > r.last+10*av.Clock) {
		x.stop()
		r = nil
	}
	if r == nil {
		if now.Before(x.retry) || x.jobs.Load() >= soundJobs {
			return
		}
		r = &soundRun{in: make(chan *av.Packet, soundQueue), audio: a, gone: make(chan struct{})}
		x.run = r
		x.silent.Store(false)
		x.jobs.Add(1)
		x.st.s.work.Go(func() {
			defer x.jobs.Add(-1)
			x.work(r)
		})
	}
	r.last = p.DTS
	select {
	case r.in <- p:
	default: // the transcoder hangs
		x.stop()
		x.retry = now.Add(x.st.s.cfg.Retry)
	}
}

func (x *instant) stop() {
	if x.run != nil {
		close(x.run.in)
		x.run = nil
	}
}

// work sends the sound to the transcoder and its answers to the viewers.
func (x *instant) work(r *soundRun) {
	defer close(r.gone)
	c, err := transcode.Dial(filepath.Join(x.st.s.cfg.TranscodeDir, transcode.Socket), transcode.Request{Name: x.st.id, Opus: true})
	if err != nil {
		slog.Warn("no sound by WebRTC", "station", x.st.id, "err", err)
		return
	}
	defer c.Close()
	first, ok := <-r.in
	if !ok {
		return
	}
	go func() {
		b := av.AppendTag(av.FLVHead(false, true), false, 0, av.AudioHeader(r.audio))
		for p := first; p != nil; p = <-r.in {
			b = av.AppendTag(b, false, uint32((p.DTS-first.DTS)*1000/av.Clock), av.Body(p))
			c.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if _, err := c.Write(b); err != nil {
				c.Close()
				return
			}
			b = b[:0]
		}
		c.Close()
	}()
	for {
		at, data, err := c.Sound()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				slog.Warn("no sound by WebRTC", "station", x.st.id, "err", err)
			}
			return
		}
		x.stream.Sound(first.DTS+at*av.Clock/48000, data)
	}
}

// ready reports whether viewers can use WebRTC now.
func (x *instant) ready() bool { return x.on() && x.stream.Ready() }

// instantStatus is for the panel.
type instantStatus struct {
	Viewers int    `json:"viewers"`
	Problem string `json:"problem,omitempty"` // b_frames, sound
}

func (x *instant) status() *instantStatus {
	if !x.on() {
		return nil
	}
	o := &instantStatus{Viewers: x.stream.Viewers()}
	if x.stream.Mixed() {
		o.Problem = "b_frames"
	} else if x.silent.Load() {
		o.Problem = "sound"
	}
	return o
}

// whep serves the address for players: POST begins a session, DELETE ends it.
func (s *Service) whep(w *counter, r *request, st *station, sid string) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Access-Control-Expose-Headers", "Location")
	if sid != "" {
		r.access.URL = "/" + st.id + "/whep/" // the session id is secret
	}
	switch {
	case r.Method == http.MethodOptions:
		h.Set("Access-Control-Allow-Methods", "POST, DELETE, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Content-Type, Authorization")
		h.Set("Access-Control-Max-Age", "86400")
		h.Set("Accept-Post", sdpType)
		w.WriteHeader(http.StatusNoContent)
		return
	case sid != "" && r.Method == http.MethodDelete && s.validSession(sid):
		s.leave(r, st, sid)
		w.WriteHeader(http.StatusOK)
		return
	case sid != "":
		http.NotFound(w, r.Request)
		return
	case r.Method != http.MethodPost:
		h.Set("Allow", "POST, OPTIONS")
		http.Error(w, "send an offer with POST (WHEP)", http.StatusMethodNotAllowed)
		return
	case !strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), sdpType):
		http.Error(w, "the offer has to be "+sdpType, http.StatusUnsupportedMediaType)
		return
	case s.sentAway(r.Header.Get("Last-Session")): // the player says which session it had
		refusal(w, errKicked)
		return
	case !st.instant.ready() || r.edge != "":
		h.Set("Retry-After", "10")
		http.Error(w, realtime.ErrNoStream.Error(), http.StatusConflict)
		return
	}
	offer, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		http.Error(w, "the offer is too long", http.StatusRequestEntityTooLarge)
		return
	}
	var addrs []netip.AddrPort
	for x := range strings.FieldsSeq(r.Header.Get(videolink.AddrsHeader)) {
		if a, err := netip.ParseAddrPort(x); err == nil {
			addrs = append(addrs, a)
		}
	}
	if len(addrs) == 0 {
		http.Error(w, "the UDP port is not open", http.StatusServiceUnavailable)
		return
	}
	sid = s.newSession()
	r.access.Service = events.ServiceHLS
	v, err := s.touch(r, st, sid, "video")
	if err != nil {
		s.metrics.rejected.Add(1)
		refusal(w, err)
		return
	}
	c, answer, err := s.instant.Watch(st.instant.stream, string(offer), addrs)
	if err != nil {
		s.leave(r, st, sid)
		status := http.StatusInternalServerError
		if errors.Is(err, realtime.ErrOffer) {
			status = http.StatusNotAcceptable
		} else if errors.Is(err, realtime.ErrNoStream) {
			status = http.StatusConflict
		}
		http.Error(w, err.Error(), status)
		return
	}
	s.viewers.mu.Lock()
	v.rtc = c
	gone := s.viewers.byKey[sid+" "+r.client.Addr().Unmap().String()] != v
	s.viewers.mu.Unlock()
	if gone { // ended meanwhile
		c.Close()
	}
	r.quiet = !s.snap.Load().Limits.LogHLSRequests
	h.Set("Content-Type", sdpType)
	h.Set("Location", "/"+st.id+"/whep/"+sid)
	w.WriteHeader(http.StatusCreated)
	io.WriteString(w, answer)
}

// tickInstant keeps the sessions of WebRTC viewers.
func (s *Service) tickInstant(now time.Time) {
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	for key, v := range s.viewers.byKey {
		if v.rtc == nil || !v.kicked.IsZero() {
			continue
		}
		n := v.rtc.Sent()
		v.bytes += n
		v.st.bytesOut.Add(n)
		s.metrics.bytesOut.Add(n)
		s.lineOut.Add(n)
		select {
		case <-v.rtc.Done():
			s.end(key, v, "client_gone")
		default:
			v.last = now
		}
	}
}
