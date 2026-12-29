package engine

import (
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/videolink"
)

// Video has a service of its own. The engine only holds the public ports and
// the certificates for it: it passes on requests for video stations, and
// connections of encoders that speak RTMP.

type video struct {
	stations atomic.Pointer[map[string]*config.Station]
	proxy    *httputil.ReverseProxy
	forEdges *httputil.ReverseProxy // requests of edge servers
	edge     videoEdge              // on an edge server
	flow     flow
	client   *http.Client
	err      atomic.Pointer[string] // the RTMP port cannot be opened

	ports map[string]net.Listener // by configured address, guarded by Engine.applyMu
	srt   map[string]*srtPort     // likewise
	udp   atomic.Int32            // its port, 0 while it is closed
	names publicAddrs

	mu     sync.Mutex
	conns  map[net.Conn]struct{} // of encoders
	closed bool
}

type bufferPool struct{ sync.Pool }

func (p *bufferPool) Get() []byte  { return *p.Pool.Get().(*[]byte) }
func (p *bufferPool) Put(b []byte) { p.Pool.Put(&b) }

func (v *video) init(e *Engine) {
	v.stations.Store(&map[string]*config.Station{})
	v.conns = map[net.Conn]struct{}{}
	v.edge.init()
	t := &http.Transport{MaxIdleConnsPerHost: 256, IdleConnTimeout: time.Minute, ResponseHeaderTimeout: 20 * time.Second, DisableCompression: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", filepath.Join(e.cfg.VideoDir, videolink.PublicSocket))
		}}
	v.client = &http.Client{Transport: t, Timeout: 2 * time.Second}
	pool := &bufferPool{}
	pool.New = func() any { b := make([]byte, 64<<10); return &b }
	v.proxy = &httputil.ReverseProxy{
		Transport: t, BufferPool: pool,
		ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(&url.URL{Scheme: "http", Host: "video"})
			p.Out.Host = p.In.Host
			h := p.Out.Header
			h.Set(videolink.ClientHeader, e.clientAddr(p.In).String())
			h.Del(videolink.ServerHeader)
			if la, ok := p.In.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
				h.Set(videolink.ServerHeader, la.String())
			}
			h.Del(videolink.SecureHeader)
			if isSecure(p.In) {
				h.Set(videolink.SecureHeader, "1")
			}
			h.Del(videolink.EdgeHeader)
			h.Set(videolink.EdgesHeader, e.videoEdges())
			if h.Del(videolink.AddrsHeader); isWHEP(p.In.URL.Path) {
				h.Set(videolink.AddrsHeader, e.udpAddrs(p.In))
			}
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			w.(*recorder).quiet = false // the video service has not written a record
			if op := (*net.OpError)(nil); errors.As(err, &op) && op.Op == "dial" {
				slog.Warn("video service not reachable", "err", err)
			}
			w.Header().Set("Retry-After", "5")
			http.Error(w, "the video service is not reachable", http.StatusBadGateway)
		},
	}
	edges := *v.proxy
	edges.Rewrite = func(p *httputil.ProxyRequest) { // the edge says itself who its visitor is
		p.SetURL(&url.URL{Scheme: "http", Host: "video"})
		p.Out.URL.Path, p.Out.URL.RawPath = strings.TrimPrefix(p.In.URL.Path, "/v1/video"), ""
		p.Out.Header.Del("Authorization")
		p.Out.Header.Set(videolink.EdgeHeader, p.In.Context().Value(edgeKey{}).(string))
	}
	v.forEdges = &edges
}

type edgeKey struct{} // id of the edge server that asks

// serveEdgeVideo passes on what an edge server asks about video.
func (e *Engine) serveEdgeVideo(w http.ResponseWriter, r *http.Request) {
	id, ok := e.edgeAuth(w, r)
	if !ok {
		return
	}
	if e.cfg.VideoDir == "" {
		http.NotFound(w, r)
		return
	}
	setTimes(w, e.requestTime)
	rec := &recorder{ResponseWriter: w, access: &events.Access{}}
	defer func() { e.video.flow.bytes.Add(rec.bytes) }()
	e.video.forEdges.ServeHTTP(rec, r.WithContext(context.WithValue(r.Context(), edgeKey{}, id)))
}

// videoEdges are the addresses that the player may be sent to.
func (e *Engine) videoEdges() string {
	var list []string
	for _, x := range e.snap.Load().Cluster.Edges {
		list = append(list, x.URL)
	}
	return strings.Join(list, " ")
}

// applyVideo is called with applyMu held.
func (e *Engine) applyVideo(s *config.Snapshot) {
	list := map[string]*config.Station{}
	for i := range s.Stations {
		if c := &s.Stations[i]; c.IsVideo() && !c.Disabled {
			list[c.ID] = c
		}
	}
	e.video.stations.Store(&list)
	if !e.running || e.cfg.VideoDir == "" || e.cfg.Edge { // encoders connect to the main server
		return
	}
	switch v := &e.video; {
	case len(list) > 0: // a port that was taken the last time is tried again
		v.err.Store(nil)
		if v.ports == nil {
			v.ports, v.srt = map[string]net.Listener{}, map[string]*srtPort{}
		}
		fail := func(err error) {
			msg := err.Error()
			v.err.Store(&msg)
			slog.Error("the port for video encoders cannot be opened", "err", err)
		}
		for _, addr := range e.cfg.SRTListen {
			if v.srt[addr] != nil {
				continue
			}
			p, err := e.listenSRT(addr)
			if err != nil {
				fail(err)
				continue
			}
			v.srt[addr] = p
			v.udp.Store(int32(p.u.LocalAddr().(*net.UDPAddr).Port))
		}
		for _, addr := range e.cfg.RTMPListen {
			if v.ports[addr] != nil {
				continue
			}
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				fail(err)
				continue
			}
			v.ports[addr] = ln
			go e.acceptVideo(&listener{Listener: ln, proxies: e.cfg.Senders, max: int64(e.cfg.MaxConnections), open: &e.metrics.connections, refused: &e.metrics.refused,
				perIP: e.cfg.MaxPerAddress, ips: &e.metrics.addresses, exempt: e.cfg.Trusted})
		}
	default:
		for _, ln := range v.ports {
			ln.Close()
		}
		for _, p := range v.srt {
			p.close()
		}
		v.ports, v.srt = nil, nil
		v.err.Store(nil)
		v.udp.Store(0)
	}
}

func (e *Engine) acceptVideo(l *listener) {
	for {
		c, err := l.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		go func() {
			defer c.Close()
			e.passVideo(c.(*clientConn).Conn, nil, false)
		}()
	}
}

// passVideo connects an encoder with the video service until one of them ends.
// first is what has already been read.
func (e *Engine) passVideo(c net.Conn, first []byte, secure bool) {
	addr := func(a net.Addr) netip.AddrPort {
		ap, _ := netip.ParseAddrPort(a.String())
		return netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	}
	h := videolink.Hello{Client: addr(c.RemoteAddr()), Server: addr(c.LocalAddr()), Secure: secure}
	if !h.Client.IsValid() || e.cfg.VideoDir == "" || len(*e.video.stations.Load()) == 0 || e.blocked(h.Client.Addr()) {
		return
	}
	s, err := net.DialTimeout("unix", filepath.Join(e.cfg.VideoDir, videolink.IngestSocket), 3*time.Second)
	if err != nil {
		slog.Warn("video service not reachable", "err", err)
		return
	}
	defer s.Close()
	v := &e.video
	v.mu.Lock()
	if v.closed {
		v.mu.Unlock()
		return
	}
	v.conns[c] = struct{}{}
	v.mu.Unlock()
	defer func() {
		v.mu.Lock()
		delete(v.conns, c)
		v.mu.Unlock()
	}()
	if videolink.WriteHello(s, h) != nil {
		return
	}
	if len(first) > 0 {
		if _, err := s.Write(first); err != nil {
			return
		}
	}
	go func() {
		io.Copy(c, s) // the video service ends connections, with a message if it has one
		c.Close()
	}()
	io.Copy(s, c)
}

func (v *video) close() {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.closed = true
	for c := range v.conns {
		c.Close()
	}
}

// isWHEP recognises /{station}/whep and what is below.
func isWHEP(path string) bool {
	_, rest, _ := strings.Cut(strings.TrimPrefix(path, "/"), "/")
	return rest == "whep" || strings.HasPrefix(rest, "whep/")
}

// routeVideo passes on requests for video stations.
func (e *Engine) routeVideo(w *recorder, r *http.Request) bool {
	list := *e.video.stations.Load()
	if len(list) == 0 || e.cfg.VideoDir == "" && !e.cfg.Edge {
		return false
	}
	id, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if id != "video-assets" && list[strings.ToLower(id)] == nil {
		return false
	}
	if e.cfg.Edge {
		e.serveVideoEdge(w, r, strings.ToLower(id))
		return true
	}
	if rest == "live.m3u8" && e.redirectVideo(w, r, strings.ToLower(id)) {
		return true
	}
	w.quiet = true // the video service writes the record
	defer func() { e.video.flow.bytes.Add(w.bytes) }()
	e.video.proxy.ServeHTTP(w, r)
	return true
}

// videoEntries are the video stations with a public page.
func (e *Engine) videoEntries(r *http.Request) (out []directoryEntry) {
	list := *e.video.stations.Load()
	if len(list) == 0 {
		return nil
	}
	live := map[string]bool{}
	if req, err := http.NewRequestWithContext(r.Context(), "GET", "http://video"+videolink.LivePath, nil); err == nil {
		if a, err := e.video.client.Do(req); err == nil {
			json.NewDecoder(io.LimitReader(a.Body, 1<<20)).Decode(&live)
			a.Body.Close()
		}
	}
	for _, c := range list {
		if c.Page.Enabled {
			out = append(out, directoryEntry{Station: c, Live: live[c.ID], HasLogo: c.Player.Logo != "", Initial: initial(c.Name), Accent: template.CSS(cmpOr(c.Player.Accent, "#e0457b"))})
		}
	}
	return out
}

// VideoAddr is where encoders of video connect, or empty while the port is closed.
func (e *Engine) VideoAddr() string {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	for _, ln := range e.video.ports {
		return ln.Addr().String()
	}
	return ""
}

// SRTAddr is the same for SRT.
func (e *Engine) SRTAddr() string {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	for _, p := range e.video.srt {
		return p.u.LocalAddr().String()
	}
	return ""
}

// SecureAddr is the first HTTPS address.
func (e *Engine) SecureAddr() string { return e.tlsAddrs[0].String() }
