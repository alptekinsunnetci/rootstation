package engine

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/geo"
	"rootstation.com/broadcast-server/internal/stream"
)

// An HLS listener has no lasting connection. It is counted through a session
// id in its playlist address and considered gone after this silence.
const hlsIdle = 30 * time.Second

// hlsServers is how many servers of a cluster a playlist names.
const hlsServers = 3

const (
	sidRandom = 12
	sidMAC    = 12
)

type hlsSessions struct {
	key    atomic.Pointer[[]byte]
	ownKey []byte // used without a cluster
	mu     sync.Mutex
	byID   map[string]*hlsSession
}

type hlsSession struct {
	mount    *mount
	publicID string    // shown to the panel instead of the secret session id
	kicked   time.Time // set: refuse requests, session is no longer counted
	access   events.Access
	agent    string
	where    geo.Place
	started  time.Time
	last     time.Time
	bytes    int64 // since the access record began
	total    int64
	release  func()
	past     map[string]time.Time // addresses that this one has replaced
	shared   bool
}

// usedBy reports whether ip is another listener with the same link, and not
// one listener whose address has changed: that one does not come back at once.
func (s *hlsSession) usedBy(ip string, now time.Time) bool {
	if s.access.SrcIP == ip {
		return false
	}
	s.shared = s.shared || now.Sub(s.past[ip]) < hlsIdle || len(s.past) >= 20
	return s.shared
}

// loadKey reads or creates the secret that signs session ids.
func loadKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err == nil && len(b) == 32 {
		return b, nil
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	b = make([]byte, 32)
	rand.Read(b)
	return b, config.WriteFileAtomic(path, b, 0o600)
}

func (h *hlsSessions) mac(raw []byte) []byte {
	m := hmac.New(sha256.New, *h.key.Load())
	m.Write(raw)
	return m.Sum(nil)[:sidMAC]
}

func (h *hlsSessions) newID() string {
	raw := make([]byte, sidRandom, sidRandom+sidMAC)
	rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(append(raw, h.mac(raw)...))
}

// valid accepts only ids we issued, so nobody can fill the table with invented ones.
func (h *hlsSessions) valid(id string) bool {
	b, err := base64.RawURLEncoding.DecodeString(id)
	return err == nil && len(b) == sidRandom+sidMAC && hmac.Equal(b[sidRandom:], h.mac(b[:sidRandom]))
}

// routeHLS handles /{station}/{mount}/hls.m3u8 and everything below /hls/.
func (e *Engine) routeHLS(w *recorder, r *http.Request) bool {
	path := r.URL.Path
	if base, ok := strings.CutSuffix(path, "/hls.m3u8"); ok {
		if m := e.lookup(base); m != nil {
			e.wake(r.Context(), m)
			e.hlsMaster(w, r, m)
			return true
		}
		return false
	}
	i := strings.LastIndex(path, "/hls/")
	if i < 0 {
		return false
	}
	m := e.lookup(path[:i])
	if m == nil {
		return false
	}
	w.access.Service, w.access.Station, w.access.Mount = events.ServiceHLS, m.station.id, m.name
	sid := r.URL.Query().Get("s")
	if !e.hls.valid(sid) {
		http.Redirect(w, r, m.path()+"/hls.m3u8", http.StatusFound)
		return true
	}
	e.wake(r.Context(), m)
	key, err := e.touchHLS(w, r, m, sid)
	if err != nil {
		e.metrics.rejected.Add(1)
		w.Header().Set("Retry-After", "30")
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return true
	}
	// The main quality is at /hls/, extra ones at /hls/{kbps}/.
	var q hlsQuality = m.hls
	file := path[i+len("/hls/"):]
	if dir, rest, ok := strings.Cut(file, "/"); ok {
		file = rest
		// After a quality was switched off, its listeners continue with the main one.
		if k, err := strconv.Atoi(dir); err != nil {
			file = ""
		} else if x := m.rendition(k); x != nil {
			q = x.r
		}
	}
	if file == "media.m3u8" {
		e.hlsMedia(w, m, q, sid)
	} else {
		e.hlsSegment(w, r, m, q, file)
	}
	e.countHLS(key, w.bytes)
	return true
}

// hlsQuality is the main stream or an extra quality of it.
type hlsQuality interface {
	Playlist() stream.Playlist
	Segment(seq uint64) *stream.Segment
}

func hlsReady(m *mount, q hlsQuality) (stream.Playlist, bool) {
	if m.Program() == nil || m.station.cfg.Load().DisableHLS {
		return stream.Playlist{}, false
	}
	p := q.Playlist()
	return p, len(p.Segments) >= 2
}

func hlsOffline(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "6")
	http.Error(w, "stream is offline", http.StatusNotFound)
}

const playlistType = "application/vnd.apple.mpegurl"

func (e *Engine) hlsMaster(w *recorder, r *http.Request, m *mount) {
	w.access.Station, w.access.Mount = m.station.id, m.name
	p, ok := hlsReady(m, m.hls)
	if !ok {
		hlsOffline(w)
		return
	}
	servers := e.targets()
	if len(servers) == 0 {
		servers = []target{{}}
	} else if err := e.checkTotals(m); err != nil {
		e.metrics.rejected.Add(1)
		w.Header().Set("Retry-After", "30")
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	e.assigned(servers[0].id)
	codecs := "mp4a.40.2"
	if p.Codec == audio.MP3 {
		codecs = "mp4a.40.34"
	}
	w.Header().Set("Content-Type", playlistType)
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprint(w, "#EXTM3U\n#EXT-X-VERSION:3\n")
	sid := e.hls.newID() // one listener, whichever quality and server is used
	variant := func(base string, bandwidth int, dir string) {
		fmt.Fprintf(w, "#EXT-X-STREAM-INF:BANDWIDTH=%d,CODECS=\"%s\"\n%s%s/hls/%smedia.m3u8?s=%s\n", bandwidth+bandwidth/20, codecs, base, m.path(), dir, sid)
	}
	// Players change to the next server when one fails.
	for _, t := range servers[:min(len(servers), hlsServers)] {
		variant(t.url, p.Bandwidth, "")
		for _, x := range m.renditions() {
			if b := x.r.Playlist().Bandwidth; x.r.Running() && b < p.Bandwidth {
				variant(t.url, b, strconv.Itoa(x.kbps)+"/")
			}
		}
	}
}

func (e *Engine) hlsMedia(w *recorder, m *mount, q hlsQuality, sid string) {
	p, ok := hlsReady(m, q)
	if !ok {
		hlsOffline(w)
		return
	}
	target := int(stream.SegmentTarget.Seconds())
	for _, s := range p.Segments {
		target = max(target, int(math.Round(s.Dur.Seconds())))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:%d\n#EXT-X-DISCONTINUITY-SEQUENCE:%d\n",
		target, p.Segments[0].Seq, p.Discontinuity)
	for _, s := range p.Segments {
		if s.Disc {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n#EXTINF:%.5f,\n%d.%s?s=%s\n",
			s.Started.UTC().Format("2006-01-02T15:04:05.000Z"), s.Dur.Seconds(), s.Seq, s.Codec, sid)
	}
	w.Header().Set("Content-Type", playlistType)
	w.Header().Set("Cache-Control", "no-store")
	w.Write([]byte(b.String()))
}

func (e *Engine) hlsSegment(w *recorder, r *http.Request, m *mount, q hlsQuality, file string) {
	num, ext, _ := strings.Cut(file, ".")
	seq, err := strconv.ParseUint(num, 10, 64)
	var s *stream.Segment
	if err == nil && !m.station.cfg.Load().DisableHLS {
		s = q.Segment(seq)
	}
	if s == nil || s.Codec.String() != ext {
		http.Error(w, "segment is gone", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", s.Codec.ContentType())
	w.Header().Set("Cache-Control", "private, max-age=60")
	http.ServeContent(w, r, "", time.Time{}, s.Reader())
}

// touchHLS finds or starts the session behind sid and returns its key.
func (e *Engine) touchHLS(w *recorder, r *http.Request, m *mount, sid string) (key string, err error) {
	now := time.Now()
	perRequest := e.snap.Load().Limits.LogHLSRequests
	w.quiet = !perRequest // the session writes the record
	e.hls.mu.Lock()
	defer e.hls.mu.Unlock()
	refuse := func(err error) (string, error) {
		w.quiet = false
		return "", err
	}
	ip := w.access.SrcIP
	key = sid + " " + m.path() + " " + ip // used when a link was passed on
	s := e.hls.byID[key]
	if s == nil {
		if s = e.hls.byID[sid]; s != nil && s.kicked.IsZero() && (s.mount != m || s.usedBy(ip, now)) {
			s = nil
		} else {
			key = sid
		}
	}
	if s != nil && !s.kicked.IsZero() {
		return refuse(errors.New("disconnected by the station"))
	}
	if s != nil {
		s.last = now
		if s.access.SrcIP != ip { // e.g. a phone moving from Wi-Fi to mobile data
			if s.past == nil {
				s.past = map[string]time.Time{}
			}
			s.past[s.access.SrcIP] = now
			e.closeHLSAccess(s, now, "address_changed")
			s.access, s.bytes = *w.access, 0
			e.openHLSAccess(s)
		}
		return key, nil
	}
	release, err := e.admit(e.clientAddr(r).Addr(), m)
	if err != nil {
		return refuse(err)
	}
	s = &hlsSession{mount: m, publicID: newID(), access: *w.access, agent: stream.CleanText(r.UserAgent(), 256), where: e.geo.Lookup(e.clientAddr(r).Addr()), started: now, last: now, release: release}
	e.hls.byID[key] = s
	m.mu.Lock()
	m.hlsListeners++
	m.joined++
	m.notePeak()
	m.mu.Unlock()
	e.openHLSAccess(s)
	return key, nil
}

func (e *Engine) openHLSAccess(s *hlsSession) {
	if !e.snap.Load().Limits.LogHLSRequests {
		e.access.Append(s.access)
	}
}

func (e *Engine) closeHLSAccess(s *hlsSession, end time.Time, reason string) {
	if e.snap.Load().Limits.LogHLSRequests {
		return
	}
	a := s.access
	a.Phase, a.End, a.BytesSent, a.Reason = "close", end.UTC(), s.bytes, reason
	e.access.Append(a)
}

func (e *Engine) countHLS(sid string, n int64) {
	e.hls.mu.Lock()
	defer e.hls.mu.Unlock()
	if s := e.hls.byID[sid]; s != nil && s.kicked.IsZero() {
		s.bytes += n
		s.total += n
		s.mount.bytesOut.Add(n)
	}
}

// endHLS must be called with the table locked.
func (e *Engine) endHLS(sid string, s *hlsSession, reason string) {
	delete(e.hls.byID, sid)
	s.release()
	s.mount.mu.Lock()
	s.mount.hlsListeners--
	s.mount.left++
	s.mount.mu.Unlock()
	e.metrics.ended(reason)
	e.recordSession(s.mount, "hls", s.agent, s.where, s.started, s.last, s.total, reason)
	e.closeHLSAccess(s, s.last, reason)
}

// sweepHLS ends sessions without a request since the given time; zero ends all.
func (e *Engine) sweepHLS(since time.Time) {
	e.hls.mu.Lock()
	defer e.hls.mu.Unlock()
	for sid, s := range e.hls.byID {
		if !s.kicked.IsZero() {
			if since.IsZero() || time.Since(s.kicked) > 5*time.Minute {
				delete(e.hls.byID, sid)
			}
			continue
		}
		if since.IsZero() || s.last.Before(since) {
			e.endHLS(sid, s, "hls_idle")
		}
	}
}

func (e *Engine) expireHLS() {
	t := time.NewTicker(5 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-e.stop:
			return
		case now := <-t.C:
			e.sweepHLS(now.Add(-hlsIdle))
		}
	}
}
