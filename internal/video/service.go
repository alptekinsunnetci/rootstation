// Package video is the video service: it receives streams from encoders, cuts
// them into HLS segments and serves viewers. It runs in its own process, so
// that nothing that happens here can interrupt the radio streams. The engine
// passes on what arrives at the public ports, see package videolink.
package video

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/geo"
	"rootstation.com/broadcast-server/internal/realtime"
	"rootstation.com/broadcast-server/internal/videolink"
)

// Version is set at build time.
var Version = "dev"

// Mount is the name that video streams have in statistics and records.
const Mount = "video"

// Config comes from the environment, see cmd/video.
type Config struct {
	ServerID     string
	DataDir      string // events, the last configuration
	RunDir       string // unix sockets
	FilesDir     string // logos, written by the panel
	GeoDir       string
	RecordDir    string // recordings; empty: a folder in DataDir
	TranscodeDir string // socket of the transcoder; empty: no smaller qualities and pictures
	ForwardDir   string // socket of the forwarder to other platforms
	SourceURL    string

	SourceTimeout time.Duration // an encoder that is silent for so long is gone
	Hold          time.Duration // how long viewers wait for an encoder to come back
	Idle          time.Duration // viewers without a request are gone
	Retry         time.Duration // how long the transcoder is left alone after a failure
}

// Service is the running video service.
type Service struct {
	cfg      Config
	started  time.Time
	verifier *auth.Verifier
	guard    atomic.Pointer[auth.Guard]
	key      []byte // signs session ids
	access   *events.Spool
	stats    *events.Spool
	geo      *geo.Reader

	applyMu    sync.Mutex
	snap       atomic.Pointer[config.Snapshot]
	configHash atomic.Pointer[string]
	stations   atomic.Pointer[map[string]*station]

	library *library
	instant *realtime.Server
	viewers viewers
	metrics counters
	rate    rate
	lineOut atomic.Int64 // bytes that left this service; viewers on edge servers get theirs from there

	servers []*http.Server
	lns     []net.Listener
	ctx     context.Context
	cancel  context.CancelFunc
	work    sync.WaitGroup
	closing atomic.Bool
}

type counters struct {
	rejected, authFailures, sources, unlogged atomic.Int64
	bytesOut, bytesIn                         atomic.Int64
}

func New(cfg Config) (*Service, error) {
	def := func(d *time.Duration, v time.Duration) {
		if *d == 0 {
			*d = v
		}
	}
	def(&cfg.SourceTimeout, 10*time.Second)
	def(&cfg.Hold, 30*time.Second)
	def(&cfg.Idle, 20*time.Second)
	def(&cfg.Retry, 30*time.Second)
	if cfg.RecordDir == "" {
		cfg.RecordDir = filepath.Join(cfg.DataDir, "recordings")
	}
	for _, d := range []string{cfg.DataDir, cfg.RecordDir} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, err
		}
	}
	s := &Service{cfg: cfg, started: time.Now(), verifier: auth.NewVerifier(), geo: geo.Open(cfg.GeoDir)}
	s.library = openLibrary(cfg.RecordDir)
	var err error
	if s.instant, err = realtime.NewServer(); err != nil {
		return nil, err
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	s.viewers.byKey = map[string]*viewer{}
	s.viewers.byAddr = map[netip.Prefix]int{}
	s.stations.Store(&map[string]*station{})
	empty := &config.Snapshot{}
	if err := empty.Validate(); err != nil {
		return nil, err
	}
	s.snap.Store(empty)
	if s.key, err = loadKey(filepath.Join(cfg.DataDir, "session.key")); err != nil {
		return nil, err
	}
	s.setGuard(10, 5*time.Minute)
	days := func(n float64) time.Duration { return time.Duration(n * 24 * float64(time.Hour)) }
	s.access, err = events.OpenSpool(filepath.Join(cfg.DataDir, "spool", "access"), func() time.Duration {
		if l := s.snap.Load().Limits; !l.Archive5651 {
			return days(l.AccessLogDays)
		}
		return days(90) // time to repair a stopped archive
	}, func() []string {
		if s.snap.Load().Limits.Archive5651 {
			return []string{events.ConsumerPanel, events.ConsumerArchive}
		}
		return []string{events.ConsumerPanel}
	}, 5<<30)
	if err != nil {
		return nil, err
	}
	s.stats, err = events.OpenSpool(filepath.Join(cfg.DataDir, "spool", "stats"), func() time.Duration { return days(90) },
		func() []string { return []string{events.ConsumerPanel} }, 5<<30)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(s.snapshotFile())
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err == nil {
		var snap *config.Snapshot
		if snap, err = config.ParseSnapshot(b); err == nil {
			s.apply(snap)
		}
	}
	if err != nil { // the panel sends it again within seconds
		slog.Error("the last configuration cannot be used", "err", err)
	}
	return s, nil
}

func (s *Service) snapshotFile() string { return filepath.Join(s.cfg.DataDir, "stations.json") }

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

func (s *Service) setGuard(failures int, window time.Duration) {
	l := auth.Limits{Pair: failures, Address: 10 * failures, Account: 10 * failures, Window: window}
	if g := s.guard.Load(); g == nil {
		g = auth.NewGuard(l)
		g.Remember(filepath.Join(s.cfg.DataDir, "known.json"), s.key)
		s.guard.Store(g)
	} else if g.Limits != l {
		s.guard.Store(g.With(l))
	}
}

// ApplyJSON takes over the configuration of the panel and keeps it for the next start.
func (s *Service) ApplyJSON(b []byte) error {
	snap, err := config.ParseSnapshot(b)
	if err != nil {
		return err
	}
	s.apply(snap)
	if err := config.WriteFileAtomic(s.snapshotFile(), b, 0o600); err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	hash := hex.EncodeToString(sum[:])
	s.configHash.Store(&hash)
	return nil
}

// apply changes settings without interrupting streams of stations that stay.
func (s *Service) apply(snap *config.Snapshot) {
	s.applyMu.Lock()
	defer s.applyMu.Unlock()
	if s.closing.Load() {
		return
	}
	old, now := *s.stations.Load(), map[string]*station{}
	for i := range snap.Stations {
		c := &snap.Stations[i]
		if !c.IsVideo() || c.Disabled {
			continue
		}
		if c.Video == nil {
			c.Video = &config.Video{}
		}
		st := old[c.ID]
		if st == nil {
			st = s.newStation(c)
		} else {
			// Whoever had the old key may have to be locked out.
			before := st.cfg.Swap(c)
			if before.SourcePasswordHash != c.SourcePasswordHash {
				st.kickVia("rtmp", "new_key")
			}
			if before.Video.SRTPassphrase != c.Video.SRTPassphrase {
				st.kickVia("srt", "new_key")
			}
		}
		now[c.ID] = st
	}
	s.snap.Store(snap)
	s.stations.Store(&now)
	s.setGuard(snap.Limits.AuthFailures, snap.Limits.AuthWindowSeconds.Duration())
	for id, st := range old {
		if now[id] == nil {
			st.remove()
		}
	}
	slog.Info("configuration applied", "video_stations", len(now))
}

func (s *Service) station(id string) *station { return (*s.stations.Load())[id] }

// Start opens the sockets.
func (s *Service) Start() error {
	if err := os.MkdirAll(s.cfg.RunDir, 0o750); err != nil {
		return err
	}
	listen := func(name string) (net.Listener, error) {
		p := filepath.Join(s.cfg.RunDir, name)
		if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		ln, err := net.Listen("unix", p)
		if err == nil {
			s.lns = append(s.lns, ln)
			err = os.Chmod(p, 0o660)
		}
		return ln, err
	}
	for name, h := range map[string]http.Handler{videolink.PublicSocket: s.publicHandler(), videolink.ControlSocket: s.controlHandler()} {
		ln, err := listen(name)
		if err != nil {
			return err
		}
		srv := &http.Server{Handler: h, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute, MaxHeaderBytes: 32 << 10,
			ErrorLog: slog.NewLogLogger(slog.Default().Handler(), slog.LevelDebug)}
		s.servers = append(s.servers, srv)
		go srv.Serve(ln)
	}
	ln, err := listen(videolink.IngestSocket)
	if err != nil {
		return err
	}
	s.work.Go(func() { s.acceptEncoders(ln) })
	datagrams, err := listen(videolink.SRTSocket)
	if err != nil {
		return err
	}
	s.work.Go(func() { s.acceptSRT(datagrams) })
	s.work.Go(s.tick)
	s.work.Go(s.cleanRecordings)
	return nil
}

// Close ends all streams and writes the last records.
func (s *Service) Close() {
	s.applyMu.Lock()
	again := s.closing.Swap(true)
	s.applyMu.Unlock()
	if again {
		return
	}
	s.cancel()
	for _, ln := range s.lns {
		ln.Close()
	}
	for _, st := range *s.stations.Load() {
		st.kick("shutdown")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	for _, srv := range s.servers {
		if srv.Shutdown(ctx) != nil {
			srv.Close()
		}
	}
	done := make(chan struct{})
	go func() { s.work.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
	for _, st := range *s.stations.Load() {
		st.rec.close()
	}
	s.sweep(time.Time{})
	s.instant.Close()
	s.access.Close()
	s.stats.Close()
	s.geo.Close()
}

// cleanRecordings deletes old recordings.
func (s *Service) cleanRecordings() {
	t := time.NewTicker(10 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-t.C:
			known := map[string]*config.Video{} // also of stations that are switched off
			snap := s.snap.Load()
			for i := range snap.Stations {
				if st := &snap.Stations[i]; st.IsVideo() && st.Video != nil {
					known[st.ID] = st.Video
				}
			}
			s.library.clean(known, now)
		}
	}
}

// tick does what has to be done regularly.
func (s *Service) tick() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	minute := time.Now().Truncate(time.Minute)
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-t.C:
			s.rate.note(now, s.lineOut.Load())
			s.tickInstant(now)
			s.sweep(now.Add(-s.cfg.Idle))
			for _, st := range *s.stations.Load() {
				st.tick(now)
			}
			if at := now.Truncate(time.Minute); at.After(minute) || at.Before(minute.Add(-time.Minute)) { // the clock may be set back
				minute = at
				s.recordMinute(at)
			}
		}
	}
}

// rate measures how much is sent to all viewers together.
type rate struct {
	mu   sync.Mutex
	list []rateMark
	mbps atomic.Int64
}

type rateMark struct {
	at    time.Time
	bytes int64
}

func (r *rate) note(now time.Time, total int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, rateMark{now, total})
	if len(r.list) > 10 {
		r.list = r.list[1:]
	}
	first := r.list[0]
	if d := now.Sub(first.at).Seconds(); d > 0 {
		r.mbps.Store(int64(float64(total-first.bytes) * 8 / 1e6 / d))
	}
}

const (
	sidRandom = 12
	sidMAC    = 12
	sidLength = (sidRandom + sidMAC) * 4 / 3
)

func (s *Service) mac(raw []byte) []byte {
	m := hmac.New(sha256.New, s.key)
	m.Write(raw)
	return m.Sum(nil)[:sidMAC]
}

func (s *Service) newSession() string {
	raw := make([]byte, sidRandom, sidRandom+sidMAC)
	rand.Read(raw)
	return base64.RawURLEncoding.EncodeToString(append(raw, s.mac(raw)...))
}

// validSession accepts only ids that this server has issued.
func (s *Service) validSession(id string) bool {
	b, err := base64.RawURLEncoding.DecodeString(id)
	return err == nil && len(b) == sidRandom+sidMAC && hmac.Equal(b[sidRandom:], s.mac(b[:sidRandom]))
}

func newID() string {
	var b [12]byte
	rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}
