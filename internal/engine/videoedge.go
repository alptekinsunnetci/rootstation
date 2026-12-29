package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/videolink"
)

// An edge fetches every piece of a video stream once from the main server and
// gives it to all of its viewers. The sessions stay on the main server, with
// all limits and records: the edge asks before it serves a new viewer, and
// reports every second who is still watching.

const (
	edgeCache    = 256 << 20        // bytes of video kept in memory
	edgeKeep     = time.Minute      // since a piece was last wanted
	edgeListKeep = time.Second / 2  // a playlist is old after that
	edgeMaxPiece = 160 << 20        // more than any segment
	edgeFetches  = 300              // at the same time
	edgeFetch    = 30 * time.Second // longest time for one
	edgeIdle     = 20 * time.Second // like in the video service
	edgeAsk      = 100              // questions about sessions at the same time
	edgeViewers  = 100_000
)

type videoEdge struct {
	mu      sync.Mutex
	files   map[string]*edgeFile
	size    int64
	viewers map[string]*edgeViewer // by session and address

	slots chan struct{} // for pieces
	asks  chan struct{} // apart from them, so that new viewers get in at any time
}

// edgeFile is an answer of the main server that several viewers share.
type edgeFile struct {
	ready  chan struct{} // closed when the rest is there
	status int
	kind   string // content type
	cache  string // Cache-Control
	body   []byte
	until  time.Time // guarded by videoEdge.mu, like size and used
	used   time.Time
}

type edgeViewer struct {
	videolink.EdgeSeen // since the last report
	last               time.Time
	status             int // of the last answer of the main server
	open               int // requests that are running
	fetches            int // pieces on their way because of him, even if he no longer waits
	load               videolink.Allowance
	fresh              bool
}

func (v *videoEdge) init() {
	v.files, v.viewers = map[string]*edgeFile{}, map[string]*edgeViewer{}
	v.slots, v.asks = make(chan struct{}, edgeFetches), make(chan struct{}, edgeAsk)
}

// count is the number of viewers on this edge.
func (v *videoEdge) count() (n int64) {
	v.mu.Lock()
	defer v.mu.Unlock()
	for _, x := range v.viewers {
		if x.status == http.StatusOK {
			n++
		}
	}
	return n
}

// serveVideoEdge answers a request for a video station on an edge. It has
// only the stream; pages are on the main server.
func (e *Engine) serveVideoEdge(w *recorder, r *http.Request, id string) {
	_, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	o := e.origin.Load()
	sub, hls := strings.CutPrefix(rest, "hls/")
	switch {
	case rest == "alive": // the player asks when nothing comes any more
		w.quiet = true
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	case o == nil:
		http.Error(w, "the main server is not known yet", http.StatusServiceUnavailable)
	case r.Method != http.MethodGet && r.Method != http.MethodHead:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
	case rest == "live.m3u8":
		e.edgeMaster(w, r, o, id)
	case hls:
		e.edgeStream(w, r, o, id, sub)
	default:
		http.NotFound(w, r)
	}
}

// edgeHeaders tells the main server who is asking.
func (e *Engine) edgeHeaders(h http.Header, r *http.Request) {
	h.Set(videolink.ClientHeader, e.clientAddr(r).String())
	if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		h.Set(videolink.ServerHeader, la.String())
	}
	h.Set("User-Agent", r.UserAgent())
}

// edgeMaster passes on the main playlist, which gives the viewer a session.
func (e *Engine) edgeMaster(w *recorder, r *http.Request, o *originClient, id string) {
	l := e.snap.Load().Limits
	if l.VideoMbps > 0 && e.video.flow.mbps.Load() >= int64(l.VideoMbps) || l.MaxListeners > 0 && e.metrics.listeners.Load()+e.video.edge.count() >= int64(l.MaxListeners) {
		e.metrics.rejected.Add(1)
		w.Header().Set("Retry-After", "30")
		w.Header().Set("Cache-Control", "no-store")
		http.Error(w, "full", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	u := "https://origin/v1/video/" + url.PathEscape(id) + "/live.m3u8"
	if r.URL.Query().Has("low") {
		u += "?low=1"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	e.edgeHeaders(req.Header, r)
	a, err := o.http.Do(req)
	if err != nil {
		e.edgeProblem(w, err)
		return
	}
	defer a.Body.Close()
	b, err := io.ReadAll(io.LimitReader(a.Body, 1<<20))
	if err != nil {
		e.edgeProblem(w, err)
		return
	}
	w.quiet = true // the main server has written the record
	for _, k := range []string{"Content-Type", "Cache-Control", "Retry-After"} {
		if x := a.Header.Get(k); x != "" {
			w.Header().Set(k, x)
		}
	}
	w.WriteHeader(a.StatusCode)
	if r.Method != http.MethodHead {
		w.Write(b)
	}
}

func (e *Engine) edgeProblem(w http.ResponseWriter, err error) {
	slog.Debug("video from the main server", "err", err)
	w.Header().Set("Retry-After", "2")
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "the main server is not reachable", http.StatusBadGateway)
}

// edgeStream serves {session}/{quality}/{file}.
func (e *Engine) edgeStream(w *recorder, r *http.Request, o *originClient, id, path string) {
	parts := strings.Split(path, "/")
	w.access.Service = events.ServiceHLS
	w.access.Station = id
	w.access.URL = "/" + id + "/hls/" // without the session, which is secret
	if len(parts) != 3 || len(parts[0]) > 64 {
		http.NotFound(w, r)
		return
	}
	w.access.URL += parts[1] + "/" + parts[2]
	key, keep, ok := edgeName(id, parts[1], parts[2], r.URL.Query())
	if !ok {
		http.NotFound(w, r)
		return
	}
	v := &e.video.edge
	kbps := e.videoKbps(id)
	x, status := e.edgeViewer(r, o, id, parts[0], w.access.URL, kbps)
	if status != http.StatusOK {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Retry-After", "30")
		http.Error(w, "not possible now", status)
		return
	}
	w.quiet = !e.snap.Load().Limits.LogHLSRequests
	defer func() {
		v.mu.Lock()
		x.open--
		x.Bytes += w.bytes
		x.load.Take(w.bytes, kbps, time.Now())
		v.mu.Unlock()
		e.video.flow.bytes.Add(w.bytes)
	}()
	f, err := v.get(r.Context(), o, x, key, keep)
	if err != nil {
		e.edgeProblem(w, err)
		return
	}
	h := w.Header()
	h.Set("Content-Type", f.kind)
	h.Set("Cache-Control", f.cache)
	h.Set("Content-Length", strconv.Itoa(len(f.body)))
	w.WriteHeader(f.status)
	if r.Method != http.MethodHead {
		w.Write(f.body)
	}
}

// edgeName is the address of a piece on the main server and how long it stays
// good. Requests that mean the same get the same name.
func edgeName(station, quality, file string, q url.Values) (name string, keep time.Duration, ok bool) {
	digits := func(s string, most int) bool {
		return s != "" && len(s) <= most && strings.Trim(s, "0123456789") == ""
	}
	if quality != "main" && !digits(quality, 4) {
		return "", 0, false
	}
	name, keep = station+"/"+quality+"/"+file, edgeKeep
	stem, segment := strings.CutSuffix(file, ".m4s")
	head, isHead := strings.CutPrefix(file, "init-")
	switch {
	case file == "media.m3u8":
		return name, edgeListKeep, true
	case file == "low.m3u8":
		if seq, part := q.Get("_HLS_msn"), q.Get("_HLS_part"); digits(seq, 19) {
			name += "?_HLS_msn=" + seq
			if digits(part, 3) {
				name += "&_HLS_part=" + part
			}
		}
		return name, edgeListKeep, true
	case segment:
		seq, part, isPart := strings.Cut(stem, ".")
		return name, keep, digits(seq, 19) && (!isPart || digits(part, 4))
	case isHead:
		id, mp4 := strings.CutSuffix(head, ".mp4")
		return name, keep, mp4 && digits(id, 19)
	}
	return "", 0, false
}

// edgeViewer finds the session of a request. A new one has to be accepted by
// the main server first.
func (e *Engine) edgeViewer(r *http.Request, o *originClient, station, session, path string, kbps int) (*edgeViewer, int) {
	v := &e.video.edge
	client := e.clientAddr(r)
	key := station + " " + session + " " + client.Addr().String()
	take := func() (*edgeViewer, int) {
		x := v.viewers[key]
		switch {
		case x == nil:
			return nil, 0
		case x.status != http.StatusOK:
			return nil, x.status
		case x.open >= videolink.PerViewer, x.fetches >= videolink.PerViewer, !x.load.Take(0, kbps, time.Now()):
			return nil, http.StatusTooManyRequests
		}
		x.open++
		x.last, x.fresh = time.Now(), true
		return x, http.StatusOK
	}
	v.mu.Lock()
	x, status := take()
	full := len(v.viewers) >= edgeViewers
	v.mu.Unlock()
	if status != 0 {
		return x, status
	}
	if full {
		return nil, http.StatusServiceUnavailable
	}
	ask := videolink.EdgeOpen{Station: station, Session: session, Client: client, Agent: r.UserAgent(), Path: path}
	if len(ask.Agent) > 512 {
		ask.Agent = ask.Agent[:512]
	}
	if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		ask.Server = la.String()
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	status, err := v.post(ctx, o, "open", ask, nil)
	if err != nil {
		slog.Debug("video session", "err", err)
		return nil, http.StatusBadGateway
	}
	if status != http.StatusOK {
		return nil, status
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.viewers[key] == nil {
		v.viewers[key] = &edgeViewer{EdgeSeen: videolink.EdgeSeen{Station: station, Session: session, Client: client.Addr()}, status: http.StatusOK}
	}
	return take()
}

// videoKbps is the limit of the station's encoder.
func (e *Engine) videoKbps(id string) int {
	if c := (*e.video.stations.Load())[id]; c != nil {
		return c.MaxBitrateKbps
	}
	return 0
}

func (v *videoEdge) post(ctx context.Context, o *originClient, what string, in, out any) (int, error) {
	select {
	case v.asks <- struct{}{}:
		defer func() { <-v.asks }()
	case <-ctx.Done():
		return 0, ctx.Err()
	}
	b, err := json.Marshal(in)
	if err != nil {
		return 0, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://origin/v1/video"+videolink.EdgePath+what, bytes.NewReader(b))
	if err != nil {
		return 0, err
	}
	a, err := o.http.Do(req)
	if err != nil {
		return 0, err
	}
	defer a.Body.Close()
	if out != nil && a.StatusCode == http.StatusOK {
		return a.StatusCode, json.NewDecoder(io.LimitReader(a.Body, 8<<20)).Decode(out)
	}
	io.Copy(io.Discard, io.LimitReader(a.Body, 4096))
	return a.StatusCode, nil
}

// get returns a piece from memory, or fetches it once for all who want it.
func (v *videoEdge) get(ctx context.Context, o *originClient, x *edgeViewer, key string, keep time.Duration) (*edgeFile, error) {
	now := time.Now()
	v.mu.Lock()
	f := v.files[key]
	if f == nil || !f.until.IsZero() && now.After(f.until) {
		if f != nil {
			v.drop(key, f)
		}
		f = &edgeFile{ready: make(chan struct{})}
		v.files[key] = f
		x.fetches++
		go func() { // goes on when the first viewer leaves
			v.fetch(o, key, f, keep)
			v.mu.Lock()
			x.fetches--
			v.mu.Unlock()
		}()
	}
	f.used = now
	if keep == edgeKeep && !f.until.IsZero() && f.status == http.StatusOK {
		f.until = now.Add(keep)
	}
	v.mu.Unlock()
	select {
	case <-f.ready:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if f.status == 0 {
		return nil, errors.New("the piece did not arrive")
	}
	return f, nil
}

func (v *videoEdge) fetch(o *originClient, key string, f *edgeFile, keep time.Duration) {
	ctx, cancel := context.WithTimeout(context.Background(), edgeFetch)
	defer cancel()
	err := func() error {
		select {
		case v.slots <- struct{}{}:
			defer func() { <-v.slots }()
		case <-ctx.Done():
			return ctx.Err()
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://origin/v1/video"+videolink.EdgePath+"live/"+key, nil)
		if err != nil {
			return err
		}
		a, err := o.http.Do(req)
		if err != nil {
			return err
		}
		defer a.Body.Close()
		if a.ContentLength > edgeMaxPiece {
			return fmt.Errorf("%d bytes are too many", a.ContentLength)
		}
		var b bytes.Buffer
		if a.ContentLength > 0 {
			b.Grow(int(a.ContentLength) + bytes.MinRead)
		}
		if n, err := b.ReadFrom(io.LimitReader(a.Body, edgeMaxPiece)); err != nil || a.ContentLength >= 0 && n != a.ContentLength {
			return cmp.Or(err, io.ErrUnexpectedEOF)
		}
		f.status, f.body = a.StatusCode, b.Bytes()
		f.kind, f.cache = a.Header.Get("Content-Type"), a.Header.Get("Cache-Control")
		return nil
	}()
	if err != nil {
		slog.Debug("video piece", "piece", key, "err", err)
	}
	if f.status != http.StatusOK { // it may come later
		keep = min(keep, edgeListKeep)
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	close(f.ready)
	f.until = time.Now().Add(keep)
	if v.files[key] != f {
		return
	}
	v.size += int64(len(f.body))
	if v.size > edgeCache {
		v.shrink()
	}
}

// drop is called with the lock held.
func (v *videoEdge) drop(key string, f *edgeFile) {
	delete(v.files, key)
	v.size -= int64(len(f.body))
}

// shrink drops what nobody has wanted for the longest time.
func (v *videoEdge) shrink() {
	type entry struct {
		key string
		f   *edgeFile
	}
	var list []entry
	for k, f := range v.files {
		if !f.until.IsZero() {
			list = append(list, entry{k, f})
		}
	}
	slices.SortFunc(list, func(a, b entry) int { return a.f.used.Compare(b.f.used) })
	for _, x := range list {
		if v.size <= edgeCache*3/4 {
			return
		}
		v.drop(x.key, x.f)
	}
}

// tick forgets old pieces and tells the main server who has been watching.
func (v *videoEdge) tick(o *originClient) {
	now := time.Now()
	var seen []videolink.EdgeSeen
	var who []*edgeViewer
	v.mu.Lock()
	for k, f := range v.files {
		if !f.until.IsZero() && now.After(f.until) {
			v.drop(k, f)
		}
	}
	for k, x := range v.viewers {
		if x.open > 0 {
			x.last, x.fresh = now, true
		}
		if x.fresh || x.Bytes > 0 {
			seen, who = append(seen, x.EdgeSeen), append(who, x)
			x.Bytes, x.fresh = 0, false
		} else if now.Sub(x.last) > edgeIdle {
			delete(v.viewers, k)
		}
	}
	v.mu.Unlock()
	if len(seen) == 0 || o == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var answers []int
	status, err := v.post(ctx, o, "seen", seen, &answers)
	v.mu.Lock()
	defer v.mu.Unlock()
	if err != nil || status != http.StatusOK || len(answers) != len(seen) {
		slog.Debug("video viewers not reported", "status", status, "err", err)
		for i, x := range who {
			x.Bytes += seen[i].Bytes
		}
		return
	}
	for i, x := range who {
		if x.status = answers[i]; x.status == http.StatusNotFound { // the main server has started again: ask anew
			delete(v.viewers, x.Station+" "+x.Session+" "+x.Client.String())
		}
	}
}

// flow measures how much video leaves this server.
type flow struct {
	bytes atomic.Int64
	mbps  atomic.Int64
	marks []flowMark // of the last seconds; for one goroutine
}

type flowMark struct {
	at    time.Time
	bytes int64
}

func (f *flow) tick(now time.Time) {
	f.marks = append(f.marks, flowMark{now, f.bytes.Load()})
	if len(f.marks) > 10 {
		f.marks = f.marks[1:]
	}
	first, last := f.marks[0], f.marks[len(f.marks)-1]
	if d := last.at.Sub(first.at).Seconds(); d > 0 {
		f.mbps.Store(int64(float64(last.bytes-first.bytes) * 8 / 1e6 / d))
	}
}

func (e *Engine) videoTick() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-e.stop:
			if e.cfg.Edge {
				e.video.edge.tick(e.origin.Load())
			}
			return
		case now := <-t.C:
			e.video.flow.tick(now)
			if e.cfg.Edge {
				e.video.edge.tick(e.origin.Load())
			}
		}
	}
}

// redirectVideo sends a viewer to an edge server. It reports false when this
// server should answer.
func (e *Engine) redirectVideo(w *recorder, r *http.Request, id string) bool {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		return false
	}
	limit := int64(e.snap.Load().Limits.VideoMbps)
	avoid := r.URL.Query().Get("avoid") // the player has just lost this one
	list := slices.DeleteFunc(e.targets(), func(x target) bool {
		if x.url == "" {
			x.video, x.mbps = true, e.video.flow.mbps.Load()
		}
		return !x.video || x.url != "" && x.url == avoid || limit > 0 && x.mbps >= limit
	})
	if len(list) == 0 || list[0].url == "" {
		return false
	}
	e.assigned(list[0].id)
	e.metrics.redirected.Add(1)
	w.Header().Set("Cache-Control", "no-store")
	to := list[0].url + "/" + id + "/live.m3u8"
	if r.URL.Query().Has("low") {
		to += "?low=1"
	}
	http.Redirect(w, r, to, http.StatusFound)
	return true
}
