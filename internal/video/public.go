package video

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/videolink"
)

const (
	playlistType = "application/vnd.apple.mpegurl"
	blockTime    = 8 * time.Second // a request may wait so long for the next part
	junkPerMin   = 60              // records of failed requests per address
	smallPerMin  = 600             // records of other single requests
)

// request is what the engine passes on for a visitor.
type request struct {
	*http.Request
	client netip.AddrPort
	access events.Access
	status int
	bytes  int64
	quiet  bool   // a session writes the record
	edge   string // the edge server that asks, or empty
}

type counter struct {
	http.ResponseWriter
	r *request
}

func (c *counter) WriteHeader(status int) {
	if c.r.status == 0 {
		c.r.status = status
	}
	c.ResponseWriter.WriteHeader(status)
}

func (c *counter) Write(b []byte) (int, error) {
	if c.r.status == 0 {
		c.r.status = http.StatusOK
	}
	n, err := c.ResponseWriter.Write(b)
	c.r.bytes += int64(n)
	return n, err
}

func (c *counter) Unwrap() http.ResponseWriter { return c.ResponseWriter }

// addrCount keeps scanners from filling the disk with records.
type addrCount struct {
	mu    sync.Mutex
	since time.Time
	n     map[netip.Prefix]int
}

func (j *addrCount) allow(a netip.Addr, perMin int) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if now := time.Now(); now.Sub(j.since) >= time.Minute || len(j.n) >= 100_000 {
		j.since, j.n = now, map[netip.Prefix]int{}
	}
	k := auth.Key(a)
	j.n[k]++
	return j.n[k] <= perMin
}

var junk, small addrCount

func (s *Service) publicHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, hr *http.Request) {
		if hr.URL.Path == videolink.LivePath && hr.Header.Get(videolink.ClientHeader) == "" { // the engine itself asks
			live := map[string]bool{}
			for id, st := range *s.stations.Load() {
				_, _, live[id] = st.live.Ready()
			}
			writeJSON(w, http.StatusOK, live)
			return
		}
		client, err := netip.ParseAddrPort(hr.Header.Get(videolink.ClientHeader))
		if err != nil && hr.Header.Get(videolink.EdgeHeader) == "" {
			http.Error(w, "this socket is for the engine", http.StatusForbidden)
			return
		}
		server, _ := netip.ParseAddrPort(hr.Header.Get(videolink.ServerHeader))
		r := &request{Request: hr, client: client, edge: hr.Header.Get(videolink.EdgeHeader)}
		r.access = events.Access{ServerID: s.cfg.ServerID, ID: newID(), Phase: "open", Service: events.ServiceHTTP, Method: hr.Method, URL: hr.URL.EscapedPath(), Status: http.StatusOK,
			SrcIP: client.Addr().Unmap().String(), SrcPort: client.Port(), Start: time.Now().UTC()}
		if server.IsValid() {
			r.access.DstIP, r.access.DstPort = server.Addr().Unmap().String(), server.Port()
		}
		if len(r.access.URL) > 512 {
			r.access.URL = r.access.URL[:512]
		}
		cw := &counter{ResponseWriter: w, r: r}
		if r.edge != "" {
			if path, ok := strings.CutPrefix(hr.URL.Path, videolink.EdgePath); ok {
				s.edgeRequest(cw, r, path)
				return
			}
			r.access.ServerID = r.edge
		}
		defer func() { s.logRequest(r) }()
		s.route(cw, r)
	})
}

func (s *Service) logRequest(r *request) {
	if r.quiet {
		return
	}
	a := r.access
	a.Status, a.BytesSent = max(r.status, http.StatusOK), r.bytes
	perRequest := a.Service == events.ServiceHLS && s.snap.Load().Limits.LogHLSRequests
	if ip := r.client.Addr(); a.Status >= 400 && !junk.allow(ip, junkPerMin) || a.Status < 400 && !perRequest && !small.allow(ip, smallPerMin) {
		s.metrics.unlogged.Add(1)
		return
	}
	a.Phase, a.End = "close", time.Now().UTC()
	s.access.AppendMinor(a)
}

// logRefused records an encoder that was not let in.
func (s *Service) logRefused(a events.Access) {
	if ip, err := netip.ParseAddr(a.SrcIP); err != nil || !junk.allow(ip, junkPerMin) {
		s.metrics.unlogged.Add(1)
		return
	}
	a.Phase, a.End = "close", time.Now().UTC()
	s.access.AppendMinor(a)
}

func (s *Service) route(w *counter, r *request) {
	if name, ok := strings.CutPrefix(r.URL.Path, "/video-assets/"); ok {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		http.ServeFileFS(w, r.Request, webFiles, "web/"+filepath.Base(name))
		return
	}
	id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	st := s.station(strings.ToLower(id))
	if st == nil {
		http.NotFound(w, r.Request)
		return
	}
	r.access.Station, r.access.Mount = st.id, Mount
	if sub, ok := strings.CutPrefix(rest, "hls/"); ok {
		s.hls(w, r, st, sub)
		return
	}
	if sub, ok := strings.CutPrefix(rest+"/", "whep/"); ok {
		s.whep(w, r, st, strings.TrimSuffix(sub, "/"))
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if id, ok := strings.CutPrefix(rest, "v/"); ok {
		s.watch(w, r, st, id)
		return
	}
	if id, ok := strings.CutPrefix(rest, "rec/"); ok {
		if name, ok := strings.CutSuffix(id, ".jpg"); ok {
			s.recordingPicture(w, r, st, name)
			return
		}
		s.recordingMaster(w, r, st, strings.TrimSuffix(id, ".m3u8"))
		return
	}
	switch rest {
	case "":
		s.page(w, r, st)
	case "player":
		s.player(w, r, st)
	case "live.m3u8":
		s.master(w, r, st)
	case "status.json":
		s.status(w, st)
	case "recordings.json":
		writeJSON(w, http.StatusOK, s.publicRecordings(st))
	case "live.jpg":
		b := st.picture.Load()
		if b == nil {
			http.Error(w, "no picture", http.StatusNotFound)
			return
		}
		sendPoster(w, *b, 15)
	case "logo":
		s.logo(w, r, st)
	default:
		http.NotFound(w, r.Request)
	}
}

func offline(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Retry-After", "5")
	http.Error(w, "stream is offline", http.StatusNotFound)
}

// master is the address that players open. It gives every viewer a session.
func (s *Service) master(w http.ResponseWriter, r *request, st *station) {
	h, bandwidth, ok := st.live.Ready()
	if !ok {
		offline(w)
		return
	}
	w.Header().Set("Content-Type", playlistType)
	w.Header().Set("Cache-Control", "no-store")
	// Parts for low latency only for our own player. Others, televisions for
	// example, get what every player has understood for years.
	list := "media"
	if r.URL.Query().Has("low") && st.cfg.Load().Video.LowLatency {
		list = "low"
	}
	fps := ""
	if f := h.Video.FPS; f > 0 {
		fps = fmt.Sprintf(",FRAME-RATE=%.3f", f)
	}
	sid := s.newSession()
	fmt.Fprint(w, "#EXTM3U\n#EXT-X-VERSION:9\n#EXT-X-INDEPENDENT-SEGMENTS\n")
	add := func(name string, h *av.Head, bandwidth int) {
		fmt.Fprintf(w, "#EXT-X-STREAM-INF:BANDWIDTH=%d,RESOLUTION=%dx%d,CODECS=\"%s\"%s\n/%s/hls/%s/%s/%s.m3u8\n", bandwidth, h.Video.Width, h.Video.Height, h.Codecs(), fps, st.id, sid, name, list)
	}
	add(mainQuality, h, bandwidth)
	for _, q := range st.ladder.ready() {
		if h, bandwidth, ok := q.live.Ready(); ok {
			add(q.name(), h, bandwidth)
		}
	}
}

// hls serves {session}/{quality}/{file}.
func (s *Service) hls(w *counter, r *request, st *station, path string) {
	sid, rest, _ := strings.Cut(path, "/")
	quality, file, _ := strings.Cut(rest, "/")
	r.access.Service = events.ServiceHLS
	open, _, _ := strings.Cut(quality, "~") // the session id is secret, like the link of a recording
	r.access.URL = "/" + st.id + "/hls/" + strings.TrimSuffix(open+"/"+file, "/")
	if !s.validSession(sid) {
		http.Error(w, "unknown session", http.StatusNotFound)
		return
	}
	if rest == "leave" && r.Method == http.MethodPost {
		s.leave(r, st, sid)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if recordingRE.MatchString(open) {
		s.recordingFile(w, r, st, sid, quality, file)
		return
	}
	live := st.quality(quality)
	if live == nil {
		gone(w)
		return
	}
	v, err := s.touch(r, st, sid, "video")
	if err == nil && !s.admit(v) {
		err = errGreedy
	}
	if err != nil {
		s.metrics.rejected.Add(1)
		refusal(w, err)
		return
	}
	r.quiet = !s.snap.Load().Limits.LogHLSRequests
	defer func() {
		s.spend(v, r.bytes)
		s.sent(v, st, r.bytes)
	}()
	s.liveFile(w, r, st, live, file)
}

// quality returns the stream with that name, or nil.
func (st *station) quality(name string) *av.Live {
	if name == mainQuality {
		return st.live
	}
	if q := st.ladder.find(name); q != nil {
		return q.live
	}
	return nil
}

// liveFile serves one piece of a stream.
func (s *Service) liveFile(w *counter, r *request, st *station, live *av.Live, file string) {
	switch {
	case file == "media.m3u8" || file == "low.m3u8":
		s.playlist(w, r, st, live, file == "low.m3u8" && st.cfg.Load().Video.LowLatency)
	case strings.HasPrefix(file, "init-") && strings.HasSuffix(file, ".mp4"):
		id, _ := strconv.ParseUint(file[5:len(file)-4], 10, 64)
		if h := live.Head(id); h != nil {
			serve(w, r, h.Data)
			return
		}
		gone(w)
	case strings.HasSuffix(file, ".m4s"):
		num, part, isPart := strings.Cut(strings.TrimSuffix(file, ".m4s"), ".")
		seq, err := strconv.ParseUint(num, 10, 64)
		if err != nil {
			gone(w)
			return
		}
		if isPart {
			i, err := strconv.Atoi(part)
			if err != nil || i < 0 {
				gone(w)
				return
			}
			p := live.Part(seq, i)
			if p == nil { // announced, comes in a moment
				ctx, cancel := context.WithTimeout(r.Context(), blockTime)
				defer cancel()
				live.Wait(ctx.Done(), seq, i)
				p = live.Part(seq, i)
			}
			if p == nil {
				gone(w)
				return
			}
			serve(w, r, p.Data)
			return
		}
		seg := live.Segment(seq)
		if seg == nil {
			gone(w)
			return
		}
		parts := make([][]byte, len(seg.Parts))
		for i, p := range seg.Parts {
			parts[i] = p.Data
		}
		serve(w, r, parts...)
	default:
		http.NotFound(w, r.Request)
	}
}

func gone(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "segment is gone", http.StatusNotFound)
}

func serve(w http.ResponseWriter, r *request, parts ...[]byte) {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=60")
	w.Header().Set("Content-Length", strconv.Itoa(n))
	if r.Method == http.MethodHead {
		return
	}
	for _, p := range parts {
		if _, err := w.Write(p); err != nil {
			return
		}
	}
}

// playlist answers at once, or when the part that the player asks for exists.
func (s *Service) playlist(w http.ResponseWriter, r *request, st *station, live *av.Live, low bool) {
	ctx, cancel := context.WithTimeout(r.Context(), blockTime)
	defer cancel()
	if q := r.URL.Query(); low && q.Has("_HLS_msn") {
		seq, err := strconv.ParseUint(q.Get("_HLS_msn"), 10, 64)
		part := -1
		if q.Has("_HLS_part") && err == nil {
			part, err = strconv.Atoi(q.Get("_HLS_part"))
		}
		if err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if !live.Wait(ctx.Done(), seq, part) && ctx.Err() == nil {
			http.Error(w, "that is too far ahead", http.StatusBadRequest)
			return
		}
	}
	text, ok := live.Playlist(low)
	if _, _, on := st.live.Ready(); !ok && on && !st.ladder.failed() { // a quality that begins again after the encoder was away
		live.WaitSegment(ctx.Done())
		text, ok = live.Playlist(low)
	}
	if !ok {
		offline(w)
		return
	}
	w.Header().Set("Content-Type", playlistType)
	w.Header().Set("Cache-Control", "no-store")
	io.WriteString(w, text)
}

// status is for pages that show whether the station is on air.
func (s *Service) status(w http.ResponseWriter, st *station) {
	c := st.cfg.Load()
	out := struct {
		Station string `json:"station"`
		Name    string `json:"name"`
		State   string `json:"state"`
		Online  bool   `json:"online"`
		Viewers *int   `json:"viewers,omitempty"`
		Width   int    `json:"width,omitempty"`
		Height  int    `json:"height,omitempty"`
		HLS     string `json:"hls"`
		Low     bool   `json:"low_latency"`
		Instant bool   `json:"webrtc"`
	}{Station: st.id, Name: c.Name, HLS: "/" + st.id + "/live.m3u8", Low: c.Video.LowLatency, Instant: st.instant.ready()}
	out.State, _ = st.state()
	h, _, ok := st.live.Ready()
	if out.Online = ok; ok {
		out.Width, out.Height = h.Video.Width, h.Video.Height
	}
	if !s.snap.Load().Limits.StatusHidesListener {
		s.viewers.mu.Lock()
		n := st.viewers
		s.viewers.mu.Unlock()
		out.Viewers = &n
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=2")
	json.NewEncoder(w).Encode(out)
}

func (s *Service) logo(w http.ResponseWriter, r *request, st *station) {
	rel := st.cfg.Load().Player.Logo
	if rel == "" || !filepath.IsLocal(rel) {
		http.Error(w, "no logo", http.StatusNotFound)
		return
	}
	f, err := os.Open(filepath.Join(s.cfg.FilesDir, rel))
	if err != nil {
		http.Error(w, "no logo", http.StatusNotFound)
		return
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	ct := http.DetectContentType(head[:n])
	switch ct {
	case "image/png", "image/jpeg", "image/webp", "image/gif":
	default:
		http.Error(w, "no logo", http.StatusNotFound)
		return
	}
	mod := time.Time{}
	if fi, err := f.Stat(); err == nil {
		mod = fi.ModTime()
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=300")
	http.ServeContent(w, r.Request, "", mod, f)
}
