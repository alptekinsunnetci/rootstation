// Package engine is the streaming server: it accepts sources, serves
// listeners and applies configuration without interrupting either.
package engine

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/cluster"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/geo"
	"rootstation.com/broadcast-server/internal/stream"
)

// Version is set at build time.
var Version = "dev"

type bufioReader = bufio.Reader

// Names of the services that read event records.
const (
	ConsumerPanel   = events.ConsumerPanel
	ConsumerArchive = events.ConsumerArchive
)

const chunkDuration = 500 * time.Millisecond

// Engine is one running server.
type Engine struct {
	cfg      *config.Engine
	started  time.Time
	verifier *auth.Verifier
	guard    atomic.Pointer[auth.Guard]
	junk     addrCount // failed requests
	small    addrCount // answers without a stream

	requestTime time.Duration
	access      *events.Spool // contains IP addresses
	stats       *events.Spool // never contains IP addresses
	geo         *geo.Reader
	metrics     counters
	hls         hlsSessions
	covers      *covers
	panel       http.Handler
	certs       *certManager // nil when no TLS port is configured

	identity     *cluster.Identity
	controlToken string // of an edge; the panel has it
	origin       atomic.Pointer[originClient]
	originErr    atomic.Pointer[string]
	edges        edges
	running      bool // this and the next two are guarded by applyMu
	clusterOpen  bool
	clusterAddrs []net.Addr
	video        video

	applyMu sync.Mutex
	snap    atomic.Pointer[config.Snapshot]
	// configHash identifies the last snapshot received over the API, so the
	// panel can tell whether the engine is up to date.
	configHash atomic.Pointer[string]
	routes     atomic.Pointer[map[string]*mount]
	stations   map[string]*station // guarded by applyMu
	order      atomic.Pointer[[]*mount]

	ipMu sync.Mutex
	ips  map[netip.Prefix]int

	conns    sync.WaitGroup // hijacked connections, see track
	connMu   sync.Mutex
	closing  atomic.Bool
	servers  []*http.Server
	addrs    []net.Addr
	tlsAddrs []net.Addr
	stop     chan struct{}
	internal []net.Addr
}

type station struct {
	id        string
	cfg       atomic.Pointer[config.Station]
	listeners atomic.Int64
	remote    atomic.Int64      // listeners on edge servers
	elsewhere atomic.Int64      // on an edge: listeners on all other servers
	mounts    map[string]*mount // guarded by Engine.applyMu
}

type mount struct {
	*stream.Mount
	station  *station
	name     string
	cfg      atomic.Pointer[config.Mount]
	hls      *stream.HLS // survives turning HLS off and on
	encoders atomic.Pointer[[]*encoder]
	copying  atomic.Bool // see watchCopy
	copy     atomic.Pointer[renditionStatus]
	file     *stream.File // guarded by Engine.applyMu
	fileMod  time.Time

	mu        sync.Mutex
	listeners map[*listenerConn]struct{}
	info      sourceInfo
	peak      int // since start
	minPeak   int // since the last full minute

	hlsListeners int
	joined, left int64 // listeners since start, on the main server with those of the edges
	remote       int   // listeners on edge servers
	remoteHLS    int
	elsewhere    int // on an edge: listeners on all other servers
	peakAll      int // most listeners on all servers together
	pull         puller
	removed      atomic.Bool
	song         songState
	recent       []playedSong // newest first

	bytesOut, bytesIn, skipped atomic.Int64
	sourceConnects             atomic.Int64
}

func (m *mount) path() string { return "/" + m.station.id + "/" + m.name }

// notePeak is called with m.mu held after a listener was added.
func (m *mount) notePeak() {
	n := len(m.listeners) + m.hlsListeners
	m.peak, m.minPeak = max(m.peak, n), max(m.minPeak, n)
}

func (m *mount) listenerCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.listeners) + m.hlsListeners
}

func New(cfg *config.Engine) (*Engine, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, err
	}
	os.MkdirAll(cfg.FallbackDir, 0o750) // fails where the panel owns it and the engine may only read
	e := &Engine{cfg: cfg, started: time.Now(), verifier: auth.NewVerifier(), requestTime: requestTime,
		stations: map[string]*station{}, ips: map[netip.Prefix]int{}, stop: make(chan struct{}), covers: newCovers()}
	empty := &config.Snapshot{}
	if err := empty.Validate(); err != nil {
		return nil, err
	}
	e.snap.Store(empty)
	e.routes.Store(&map[string]*mount{})
	e.order.Store(&[]*mount{})
	var err error
	if e.hls.ownKey, err = loadKey(filepath.Join(cfg.DataDir, "hls.key")); err != nil {
		return nil, err
	}
	e.hls.key.Store(&e.hls.ownKey)
	e.setGuard(10, 5*time.Minute)
	if err := e.loadCluster(); err != nil {
		return nil, err
	}
	e.panel = e.newPanelProxy()
	e.video.init(e)
	e.hls.byID = map[string]*hlsSession{}
	if len(cfg.TLS.Listen) > 0 {
		if e.certs, err = newCertManager(cfg); err != nil {
			return nil, err
		}
	}
	e.geo = geo.Open(cfg.GeoDir)
	days := func(n float64) time.Duration { return time.Duration(n * 24 * float64(time.Hour)) }
	e.access, err = events.OpenSpool(filepath.Join(cfg.DataDir, "spool", "access"), func() time.Duration {
		if l := e.snap.Load().Limits; !l.Archive5651 {
			return days(l.AccessLogDays)
		}
		return days(90) // time to repair a stopped archive
	}, func() []string {
		if e.snap.Load().Limits.Archive5651 {
			return []string{ConsumerPanel, ConsumerArchive}
		}
		return []string{ConsumerPanel}
	}, cfg.SpoolMaxBytes)
	if err != nil {
		return nil, err
	}
	e.stats, err = events.OpenSpool(filepath.Join(cfg.DataDir, "spool", "stats"), func() time.Duration { return days(90) },
		func() []string { return []string{ConsumerPanel} }, cfg.SpoolMaxBytes)
	return e, err
}

// setGuard limits wrong source passwords. An address may have more of them for
// several stations than for one, because one automation server often feeds many.
func (e *Engine) setGuard(failures int, window time.Duration) {
	l := auth.Limits{Pair: failures, Address: 10 * failures, Account: 10 * failures, Window: window}
	if g := e.guard.Load(); g == nil {
		g = auth.NewGuard(l)
		g.Remember(filepath.Join(e.cfg.DataDir, "known.json"), e.hls.ownKey)
		e.guard.Store(g)
	} else if g.Limits != l {
		e.guard.Store(g.With(l))
	}
}

// Apply switches to a validated snapshot. Mounts that stay keep their
// listeners and sources.
func (e *Engine) Apply(s *config.Snapshot) error {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	if e.closing.Load() {
		return errors.New("engine is shutting down")
	}
	routes := map[string]*mount{}
	var order []*mount
	seen := map[*mount]bool{}
	for i := range s.Stations {
		sc := &s.Stations[i]
		if sc.Disabled || sc.IsVideo() { // the video service has those
			continue
		}
		st := e.stations[sc.ID]
		if st == nil {
			st = &station{id: sc.ID, mounts: map[string]*mount{}}
			e.stations[sc.ID] = st
		}
		st.cfg.Store(sc)
		for j := range sc.Mounts {
			mc := &sc.Mounts[j]
			m := st.mounts[mc.Name]
			if m == nil {
				m = &mount{station: st, name: mc.Name, hls: e.newHLS(), listeners: map[*listenerConn]struct{}{}}
				m.Mount = stream.NewMount("/"+sc.ID+"/"+mc.Name, stream.Options{ChunkDur: chunkDuration, Hold: mc.Hold.Duration()})
				st.mounts[mc.Name] = m
			}
			m.cfg.Store(mc)
			seen[m] = true
			order = append(order, m)
			routes[m.path()] = m
			routes["/"+config.AutoAlias(sc.ID, mc.Name)] = m
		}
	}
	for _, m := range order { // chosen names never replace the ones above
		for _, a := range m.cfg.Load().Aliases {
			if routes["/"+a] == nil {
				routes["/"+a] = m
			}
		}
	}
	// Options come second, because a backup mount may be defined later in the list.
	for _, m := range order {
		m.SetOptions(e.mountOptions(m))
		e.syncEncoders(m, m.station.cfg.Load().Renditions)
	}
	e.routes.Store(&routes)
	e.order.Store(&order)
	e.snap.Store(s)
	e.applyCluster(s)
	e.applyVideo(s)
	if e.certs != nil {
		e.certs.manage(s.TLS)
	}
	e.setGuard(s.Limits.AuthFailures, s.Limits.AuthWindowSeconds.Duration())
	for id, st := range e.stations {
		for name, m := range st.mounts {
			if !seen[m] {
				m.removed.Store(true)
				m.Close()
				e.syncEncoders(m, nil)
				if m.file != nil {
					m.file.Close()
				}
				delete(st.mounts, name)
			}
		}
		if len(st.mounts) == 0 && !hasStation(s, id) {
			delete(e.stations, id)
		}
	}
	slog.Info("configuration applied", "stations", len(s.Stations), "mounts", len(order))
	return nil
}

func hasStation(s *config.Snapshot, id string) bool {
	for i := range s.Stations {
		if s.Stations[i].ID == id && !s.Stations[i].Disabled && !s.Stations[i].IsVideo() {
			return true
		}
	}
	return false
}

func (e *Engine) mountOptions(m *mount) stream.Options {
	mc, sc := m.cfg.Load(), m.station.cfg.Load()
	o := stream.Options{
		Hold: mc.Hold.Duration(), GiveUp: mc.GiveUp.Duration(), Burst: mc.Burst.Duration(),
		ChunkDur: chunkDuration, FileTitle: mc.FallbackTitle,
		OnStateLog: func(from, to stream.State) {
			slog.Info("mount state", "mount", m.path(), "from", from.String(), "to", to.String())
		},
	}
	if o.FileTitle == "" {
		o.FileTitle = sc.Name
	}
	if e.cfg.Edge { // the main server plays the backup and decides when to give up
		if o.GiveUp = max(o.GiveUp, 30*time.Second) + 10*time.Second; !sc.DisableHLS {
			o.HLS = m.hls
		}
		return o
	}
	if b := m.station.mounts[mc.FallbackMount]; b != nil {
		o.Backup = b.Mount
	}
	if !sc.DisableHLS {
		o.HLS = m.hls
	}
	o.File = e.openFallback(m, mc.FallbackFile)
	return o
}

func (e *Engine) newHLS() *stream.HLS {
	if e.cfg.Edge {
		return stream.NewReplicaHLS()
	}
	return stream.NewHLS()
}

// openFallback reuses the open file unless its path or content changed.
func (e *Engine) openFallback(m *mount, rel string) *stream.File {
	old := m.file
	if rel == "" {
		m.file = nil
	} else {
		path := filepath.Join(e.cfg.FallbackDir, rel)
		st, err := os.Stat(path)
		if err == nil && old != nil && old.Path == path && st.ModTime().Equal(m.fileMod) {
			return old
		}
		var f *stream.File
		if err == nil {
			f, err = stream.OpenFile(path, chunkDuration)
		}
		if err != nil {
			slog.Error("backup file not usable", "mount", m.path(), "err", err)
			m.file = nil
		} else {
			m.file, m.fileMod = f, st.ModTime()
		}
	}
	if old != nil {
		// The mount may be reading it right now; close it once that is over.
		time.AfterFunc(5*time.Second, func() { old.Close() })
	}
	return m.file
}

// ApplyJSON validates and applies a snapshot and stores it as the last known good one.
func (e *Engine) ApplyJSON(b []byte) error {
	s, err := config.ParseSnapshot(b)
	if err != nil {
		return err
	}
	if err := e.Apply(s); err != nil {
		return err
	}
	out, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	if err := config.WriteFileAtomic(e.cfg.StationsFile, append(out, '\n'), 0o600); err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	hash := hex.EncodeToString(sum[:])
	e.configHash.Store(&hash)
	return nil
}

// Reload reads the station file again.
func (e *Engine) Reload() error {
	s, err := config.LoadSnapshot(e.cfg.StationsFile)
	if err != nil {
		return err
	}
	return e.Apply(s)
}

// Start opens all listening sockets.
func (e *Engine) Start() error {
	open := func(addrs []string, h http.Handler, tc *tls.Config) error {
		for _, addr := range addrs {
			ln, err := net.Listen("tcp", addr)
			if err != nil {
				return err
			}
			if tc != nil {
				e.tlsAddrs = append(e.tlsAddrs, ln.Addr())
			} else {
				e.addrs = append(e.addrs, ln.Addr())
			}
			e.serve(&listener{Listener: ln, tls: tc, proxies: e.cfg.Senders, max: int64(e.cfg.MaxConnections), open: &e.metrics.connections, refused: &e.metrics.refused,
				perIP: e.cfg.MaxPerAddress, ips: &e.metrics.addresses, exempt: e.cfg.Trusted, rtmp: e.passVideo}, h)
		}
		return nil
	}
	if err := open(e.cfg.Listen, e.publicHandler(), nil); err != nil {
		return err
	}
	if e.certs != nil {
		if err := open(e.cfg.TLS.HTTPListen, e.certs.challengeHandler(e.redirectHandler()), nil); err != nil {
			return err
		}
		if err := open(e.cfg.TLS.Listen, e.publicHandler(), e.certs.tlsConfig()); err != nil {
			return err
		}
		e.certs.start(e.snap.Load().TLS)
	}
	e.applyMu.Lock()
	e.running = true
	e.applyCluster(e.snap.Load())
	e.applyVideo(e.snap.Load())
	e.applyMu.Unlock()
	if e.cfg.Edge {
		go e.reportLoop()
	}
	go e.expireHLS()
	go e.videoTick()
	go e.recordStats()
	go e.covers.run(e.stop)
	if e.cfg.Internal != "" {
		host, _, err := net.SplitHostPort(e.cfg.Internal)
		if ip, perr := netip.ParseAddr(host); err != nil || perr != nil && host != "localhost" || perr == nil && !ip.IsLoopback() {
			return fmt.Errorf("internal_listen %q must be a loopback address", e.cfg.Internal)
		}
		ln, err := net.Listen("tcp", e.cfg.Internal)
		if err != nil {
			return err
		}
		e.internal = append(e.internal, ln.Addr())
		e.serve(ln, e.internalHandler(false))
	}
	if p := e.cfg.InternalSocket; p != "" {
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		ln, err := net.Listen("unix", p)
		if err != nil {
			return err
		}
		if err := os.Chmod(p, 0o660); err != nil {
			return err
		}
		e.serve(ln, e.internalHandler(true))
	}
	return nil
}

func (e *Engine) serve(ln net.Listener, h http.Handler) {
	srv := &http.Server{
		Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 60 * time.Second,
		MaxHeaderBytes: 16 << 10, ConnContext: func(ctx context.Context, c net.Conn) context.Context {
			if cc, ok := c.(*clientConn); ok {
				if _, secure := cc.Conn.(*tls.Conn); secure {
					return context.WithValue(ctx, secureKey{}, true)
				}
			}
			return ctx
		},
		ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug),
	}
	e.servers = append(e.servers, srv)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("listener stopped", "addr", ln.Addr().String(), "err", err)
		}
	}()
}

// Addr is the first public address, useful when port 0 was configured.
func (e *Engine) Addr() string { return e.addrs[0].String() }

// ClusterAddr is where other servers connect, or empty while the port is closed.
func (e *Engine) ClusterAddr() string {
	e.applyMu.Lock()
	defer e.applyMu.Unlock()
	if len(e.clusterAddrs) == 0 {
		return ""
	}
	return e.clusterAddrs[0].String()
}

// InternalAddr is the loopback address of the internal API.
func (e *Engine) InternalAddr() string { return e.internal[0].String() }

// track registers a connection that Close has to wait for. It reports false
// when the engine is already closing.
func (e *Engine) track() bool {
	e.connMu.Lock()
	defer e.connMu.Unlock()
	if e.closing.Load() {
		return false
	}
	e.conns.Add(1)
	return true
}

// Close stops everything and writes the remaining events.
func (e *Engine) Close() {
	e.connMu.Lock()
	again := e.closing.Swap(true)
	e.connMu.Unlock()
	if again {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	close(e.stop)
	if e.cfg.Edge {
		e.report(ctx) // the main server then sends nobody here any more
	}
	if e.certs != nil {
		e.certs.close()
	}
	e.video.close()
	e.applyMu.Lock()
	for _, st := range e.stations {
		for _, m := range st.mounts {
			m.Close()
		}
	}
	e.applyMu.Unlock()
	// A listener that does not read would hold its connection longer than this
	// waits, and its records would be lost.
	kick := time.AfterFunc(1500*time.Millisecond, e.kickAll)
	defer kick.Stop()
	for _, s := range e.servers {
		if s.Shutdown(ctx) != nil {
			s.Close()
		}
	}
	done := make(chan struct{})
	go func() { e.conns.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	e.sweepHLS(time.Time{})
	e.access.Close()
	e.stats.Close()
	e.geo.Close()
}

func (e *Engine) kickAll() {
	e.applyMu.Lock()
	var all []*listenerConn
	for _, st := range e.stations {
		for _, m := range st.mounts {
			m.mu.Lock()
			for l := range m.listeners {
				all = append(all, l)
			}
			m.mu.Unlock()
		}
	}
	e.applyMu.Unlock()
	for _, l := range all {
		l.Kick("shutdown")
	}
}

func (e *Engine) lookup(path string) *mount {
	p := strings.ToLower(strings.TrimRight(path, "/"))
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (*e.routes.Load())[p]
}

// publicURL is the base address shown to clients.
func (e *Engine) publicURL() string {
	if d := e.snap.Load().TLS.StreamDomain; d != "" && len(e.tlsAddrs) > 0 {
		return "https://" + d
	}
	port := ""
	if len(e.addrs) > 0 {
		if _, p, err := net.SplitHostPort(e.addrs[0].String()); err == nil && p != "80" {
			port = ":" + p
		}
	}
	return "http://" + e.cfg.Hostname + port
}

func (e *Engine) blocked(ip netip.Addr) bool {
	blocks := e.snap.Load().Blocks
	if len(blocks) == 0 {
		return false
	}
	now := time.Now()
	for _, b := range blocks {
		if b.Prefix.Contains(ip.Unmap()) && now.Before(b.Until) {
			return true
		}
	}
	return false
}

type secureKey struct{}

// isSecure reports whether the client itself connected over TLS. net/http
// cannot tell, because our connection type hides the TLS one.
func isSecure(r *http.Request) bool { return r.Context().Value(secureKey{}) != nil }

func newID() string {
	var b [12]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}
