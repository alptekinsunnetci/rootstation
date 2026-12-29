// Package panel is the management API and web interface.
package panel

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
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

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"rootstation.com/broadcast-server/internal/auth"
)

// Config comes from environment variables, see FromEnv.
type Config struct {
	Listen       string
	DatabaseURL  string
	EngineSocket string
	VideoSocket  string // empty: the video service is not installed
	DataDir      string // encryption key
	MediaDir     string // shared with engine and media
	MediaURL     string
	BackupDir    string // files of the backup service, read-only
	ClickHouse   string // http://user:password@host:8123/database
	GeoURL       string // download service, replaced in tests
	ArchiveURL   string // 5651 archive, empty when not installed
	ArchiveToken string
	ServerID     string
	SetupCode    string
	StreamDomain string // initial settings for a fresh installation
	PanelDomain  string
	ACMEEmail    string
	SourceURL    string
	Version      string
	Direct       bool // visitors reach the panel without the engine's proxy
}

// directBind reports whether a published address can be reached from other
// computers. Anything unclear counts as reachable.
func directBind(bind string) bool {
	if bind == "" {
		return false
	}
	ap, err := netip.ParseAddrPort(bind)
	return err != nil || !ap.Addr().IsLoopback()
}

func envOr(k, def string) string {
	if p := os.Getenv(k + "_FILE"); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func FromEnv() Config {
	return Config{
		Listen: envOr("PANEL_LISTEN", ":8080"), DatabaseURL: envOr("DATABASE_URL", ""),
		EngineSocket: envOr("ENGINE_SOCKET", "/run/rootstation/engine.sock"), VideoSocket: envOr("VIDEO_SOCKET", ""), DataDir: envOr("DATA_DIR", "/var/lib/rootstation-panel"),
		MediaDir: envOr("MEDIA_DIR", "/var/lib/rootstation-media"), MediaURL: envOr("MEDIA_URL", "http://media:8090"), BackupDir: envOr("BACKUP_FILES", "/backups"),
		ClickHouse: envOr("CLICKHOUSE_URL", ""), GeoURL: envOr("MAXMIND_URL", "https://download.maxmind.com"),
		ArchiveURL: strings.TrimSuffix(envOr("ARCHIVE_URL", ""), "/"), ArchiveToken: envOr("ARCHIVE_TOKEN", ""),
		ServerID: envOr("SERVER_ID", "srv1"), SetupCode: envOr("SETUP_CODE", ""),
		StreamDomain: strings.ToLower(envOr("STREAM_DOMAIN", "")), PanelDomain: strings.ToLower(envOr("PANEL_DOMAIN", "")), ACMEEmail: envOr("ACME_EMAIL", ""),
		SourceURL: envOr("SOURCE_CODE_URL", ""), Direct: directBind(envOr("PANEL_BIND", "")),
	}
}

type Server struct {
	cfg      Config
	db       *pgxpool.Pool
	engine   *engineClient
	box      *box
	verifier *auth.Verifier
	logins   *auth.Guard // passwords
	codes    *auth.Guard // second factor
	web      fs.FS
	stats    *clickhouse // nil when statistics are off
	statsErr atomic.Pointer[string]
	geoErr   atomic.Pointer[string]
	geoNow   chan struct{}

	archiveNow  chan struct{}
	archiveWarn atomic.Pointer[[]string]

	syncNow   chan struct{}
	edgesNow  chan struct{}
	edgeMu    sync.Mutex
	edges     []*edge // guarded by edgeMu
	filesNow  chan struct{}
	videosNow chan struct{}

	conversionsMu sync.Mutex
	conversions   map[string][]time.Time
	live          atomic.Pointer[engineStatus]
	liveErr       atomic.Pointer[string]
	syncErr       atomic.Pointer[string]
	video         *engineClient // nil when it is not installed
	videoNow      chan struct{}
	videoLive     atomic.Pointer[engineStatus]
	videoErr      atomic.Pointer[string]
	setupMu       sync.Mutex

	rollMu  sync.RWMutex // locked while detailed sessions become totals
	drainMu sync.Map     // spool -> *sync.Mutex
	uploads sync.Map     // ids of the users who are sending a file
	tickets tickets
}

func New(ctx context.Context, cfg Config, web fs.FS) (*Server, error) {
	if cfg.DatabaseURL == "" {
		return nil, errors.New("DATABASE_URL is not set")
	}
	for _, d := range []string{cfg.DataDir, filepath.Join(cfg.MediaDir, "uploads"), filepath.Join(cfg.MediaDir, "fallback")} {
		if err := os.MkdirAll(d, 0o750); err != nil {
			return nil, err
		}
	}
	b, err := openBox(filepath.Join(cfg.DataDir, "secret.key"))
	if err != nil {
		return nil, err
	}
	db, err := openDB(ctx, cfg.DatabaseURL)
	if err != nil {
		return nil, err
	}
	s := &Server{cfg: cfg, db: db, box: b, engine: newEngineClient(cfg.EngineSocket), verifier: auth.NewVerifier(),
		logins: auth.NewGuard(auth.Limits{Pair: 10, Address: 30, Account: 50, Window: 15 * time.Minute}),
		codes:  auth.NewGuard(auth.Limits{Pair: 5, Address: 10, Account: 10, Window: 15 * time.Minute}), web: web, syncNow: make(chan struct{}, 1), edgesNow: make(chan struct{}, 1), filesNow: make(chan struct{}, 1), videosNow: make(chan struct{}, 1), conversions: map[string][]time.Time{}, geoNow: make(chan struct{}, 1), archiveNow: make(chan struct{}, 1), videoNow: make(chan struct{}, 1)}
	if cfg.VideoSocket != "" {
		s.video = newEngineClient(cfg.VideoSocket)
	}
	s.logins.Remember(filepath.Join(cfg.DataDir, "known-logins.json"), b.hash)
	s.codes.Remember(filepath.Join(cfg.DataDir, "known-codes.json"), b.hash)
	if cfg.ClickHouse != "" {
		if s.stats, err = newClickhouse(cfg.ClickHouse); err != nil {
			return nil, err
		}
	}
	if _, err := db.Exec(ctx, `INSERT INTO servers (id) VALUES ($1) ON CONFLICT DO NOTHING`, cfg.ServerID); err != nil {
		return nil, err
	}
	return s, s.seedSettings(ctx)
}

// Run starts the background work and serves HTTP until ctx ends.
func (s *Server) Run(ctx context.Context) error {
	defer s.db.Close()
	if s.setupNeeded(ctx) && s.cfg.SetupCode == "" {
		s.cfg.SetupCode = randomToken(12)
		slog.Warn("first start: open the panel and enter this setup code", "setup_code", s.cfg.SetupCode)
	}
	var wg sync.WaitGroup
	wg.Go(func() { s.syncLoop(ctx) })
	wg.Go(func() { s.edgeLoop(ctx) })
	wg.Go(func() { s.filesLoop(ctx) })
	wg.Go(func() { s.housekeeping(ctx) })
	wg.Go(func() { s.geoLoop(ctx) })
	wg.Go(func() { s.archiveLoop(ctx) })
	if s.video != nil {
		wg.Go(func() { s.videoLoop(ctx) })
	}
	if s.stats != nil {
		wg.Go(func() { s.statsLoop(ctx) })
	}
	srv := &http.Server{Addr: s.cfg.Listen, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second, IdleTimeout: 2 * time.Minute,
		BaseContext: func(net.Listener) context.Context { return context.WithoutCancel(ctx) }}
	errc := make(chan error, 1)
	go func() { errc <- srv.ListenAndServe() }()
	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	sh, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	srv.Shutdown(sh)
	wg.Wait()
	return nil
}

// changed sends a new configuration to all engines soon.
func (s *Server) changed() {
	poke(s.syncNow)
	poke(s.edgesNow)
	poke(s.videoNow)
}

func poke(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

// apiError is sent to the client. Code is stable; the web interface translates it.
type apiError struct {
	Status int    `json:"-"`
	Code   string `json:"code"`
	Msg    string `json:"message"`
}

func (e *apiError) Error() string { return e.Msg }

func fail(status int, code, msg string) error { return &apiError{status, code, msg} }

var (
	errNotFound  = fail(http.StatusNotFound, "not_found", "not found")
	errForbidden = fail(http.StatusForbidden, "forbidden", "not allowed")
)

func invalid(format string, a ...any) error {
	return fail(http.StatusBadRequest, "invalid", fmt.Sprintf(format, a...))
}

// call is one API request.
type call struct {
	W    http.ResponseWriter
	R    *http.Request
	S    *Server
	User *user
	Key  bool // signed in with an API key
}

func (c *call) ctx() context.Context { return c.R.Context() }

func (c *call) read(v any) error {
	d := json.NewDecoder(http.MaxBytesReader(c.W, c.R.Body, 1<<20))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return invalid("invalid request: %v", err)
	}
	return nil
}

func (c *call) json(v any) error {
	c.W.Header().Set("Content-Type", "application/json; charset=utf-8")
	c.W.Header().Set("Cache-Control", "no-store")
	return json.NewEncoder(c.W).Encode(v)
}

func (c *call) done() error { c.W.WriteHeader(http.StatusNoContent); return nil }

// ip is the client address as reported by the engine's proxy. When the panel
// port is open to other computers anyone could write that header, and a new
// address for every attempt would defeat the limit on wrong passwords.
func (c *call) ip() netip.Addr {
	if !c.S.cfg.Direct {
		if a, err := netip.ParseAddr(c.R.Header.Get("X-Forwarded-For")); err == nil {
			return a
		}
	}
	ap, _ := netip.ParseAddrPort(c.R.RemoteAddr)
	return ap.Addr().Unmap()
}

// audit records who did what. A failure to record fails the action's response
// but never undoes the action silently; callers pass their transaction.
func (c *call) audit(tx pgxExec, action, target string, detail any) error {
	if detail == nil {
		detail = map[string]any{}
	}
	var id *int64
	actor := "setup"
	if c.User != nil {
		id, actor = &c.User.ID, c.User.Email
		if c.Key {
			actor += " (API)"
		}
	}
	_, err := tx.Exec(c.ctx(), `INSERT INTO audit_log (user_id, actor, action, target, detail) VALUES ($1, $2, $3, $4, $5)`, id, actor, action, target, detail)
	return err
}

type pgxExec interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// tx runs f in a transaction.
func (c *call) tx(f func(tx pgx.Tx) error) error { return pgx.BeginFunc(c.ctx(), c.S.db, f) }

type handler func(c *call) error

func (s *Server) wrap(h handler) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		c := &call{W: w, R: r, S: s}
		err := h(c)
		if err == nil {
			return
		}
		var ae *apiError
		var ee *engineError
		var pe *pgconn.PgError
		switch {
		case errors.As(err, &ae):
		case errors.Is(err, pgx.ErrNoRows):
			errors.As(errNotFound, &ae)
		case errors.As(err, &pe) && pe.Code == "23505":
			ae = &apiError{http.StatusConflict, "exists", "already exists"}
		case errors.As(err, &pe) && (pe.Code == "23514" || pe.Code == "23503"):
			ae = &apiError{http.StatusBadRequest, "invalid", "value not allowed: " + pe.ConstraintName}
		case errors.Is(err, auth.ErrBlocked):
			ae = &apiError{http.StatusTooManyRequests, "too_many", "too many failed attempts, try again later"}
		case errors.Is(err, auth.ErrBusy):
			ae = &apiError{http.StatusServiceUnavailable, "busy", "too many logins at the same time, try again"}
		case errors.As(err, &ee) && ee.Status == http.StatusNotFound:
			errors.As(errNotFound, &ae)
		case errors.As(err, &ee):
			ae = &apiError{http.StatusBadGateway, "engine", ee.Msg}
		default:
			slog.Error("request failed", "method", r.Method, "path", r.URL.Path, "err", err)
			ae = &apiError{http.StatusInternalServerError, "internal", "internal error"}
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(ae.Status)
		json.NewEncoder(w).Encode(map[string]any{"error": ae})
	}
}

// Handler returns all routes.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	public := func(p string, h handler) { mux.HandleFunc(p, s.wrap(h)) }
	// early is what a user can do before setting up a required second factor.
	early := func(p string, h handler) { mux.HandleFunc(p, s.wrap(signedIn(h))) }
	user := func(p string, h handler) { early(p, enrolled(h)) }
	admin := func(p string, h handler) { user(p, adminOnly(h)) }
	// An API key that got into wrong hands must not give access that outlives it.
	person := func(p string, h handler) { user(p, noKey(h)) }

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	public("GET /api/v1/setup", (*call).setupState)
	public("POST /api/v1/setup", (*call).setup)
	public("POST /api/v1/login", (*call).login)
	early("POST /api/v1/logout", (*call).logout)
	early("GET /api/v1/me", (*call).me)
	person("PUT /api/v1/me/password", (*call).changePassword)
	early("POST /api/v1/me/totp", noKey((*call).totpStart))
	early("PUT /api/v1/me/totp", noKey((*call).totpEnable))
	person("DELETE /api/v1/me/totp", (*call).totpDisable)
	person("POST /api/v1/me/recovery-codes", (*call).recoveryRenew)

	user("GET /api/v1/overview", (*call).overview)
	user("GET /api/v1/stations", (*call).stationList)
	admin("POST /api/v1/stations", (*call).stationCreate)
	user("GET /api/v1/stations/{id}", (*call).stationGet)
	user("PUT /api/v1/stations/{id}", (*call).stationUpdate)
	admin("PUT /api/v1/stations/{id}/admin", (*call).stationAdminUpdate)
	admin("DELETE /api/v1/stations/{id}", (*call).stationDelete)
	user("POST /api/v1/stations/{id}/password", (*call).stationPassword)
	user("POST /api/v1/stations/{id}/mounts", (*call).mountCreate)
	user("PUT /api/v1/stations/{id}/mounts/{mount}", (*call).mountUpdate)
	user("DELETE /api/v1/stations/{id}/mounts/{mount}", (*call).mountDelete)
	user("DELETE /api/v1/stations/{id}/mounts/{mount}/source", (*call).sourceKick)
	user("GET /api/v1/stations/{id}/listeners", (*call).listenerList)
	user("DELETE /api/v1/stations/{id}/listeners/{listener}", (*call).listenerKick)
	user("GET /api/v1/stations/{id}/profile", (*call).profile)
	user("PUT /api/v1/stations/{id}/backup-file", (*call).backupUpload)
	user("DELETE /api/v1/stations/{id}/backup-file", (*call).backupDelete)
	user("PUT /api/v1/stations/{id}/logo", (*call).logoUpload)
	user("DELETE /api/v1/stations/{id}/logo", (*call).logoDelete)

	user("GET /api/v1/stations/{id}/recordings", (*call).recordingList)
	user("PUT /api/v1/stations/{id}/recordings", (*call).recordSettings)
	user("PATCH /api/v1/stations/{id}/recordings/{recording}", (*call).recordingChange)
	user("DELETE /api/v1/stations/{id}/recordings/{recording}", (*call).recordingDelete)
	user("GET /api/v1/stations/{id}/recordings/{recording}/file", (*call).recordingFile)
	user("PUT /api/v1/stations/{id}/page", (*call).stationPage)
	user("POST /api/v1/stations/{id}/srt", (*call).srtCreate)
	user("DELETE /api/v1/stations/{id}/srt", (*call).srtDelete)
	user("POST /api/v1/stations/{id}/targets", (*call).targetCreate)
	user("PUT /api/v1/stations/{id}/targets/{target}", (*call).targetUpdate)
	user("DELETE /api/v1/stations/{id}/targets/{target}", (*call).targetDelete)

	user("GET /api/v1/stations/{id}/report", (*call).reportStation)
	user("GET /api/v1/stations/{id}/timeline", (*call).timeline)
	user("GET /api/v1/stations/{id}/songs", (*call).songs)
	user("GET /api/v1/stations/{id}/report/now", (*call).reportStationNow)
	admin("GET /api/v1/report", (*call).reportServer)
	admin("GET /api/v1/report/now", (*call).reportServerNow)
	admin("GET /api/v1/access-log", (*call).accessLog)
	admin("DELETE /api/v1/access-log", (*call).accessLogDelete)

	admin("GET /api/v1/servers", (*call).serverList)
	admin("POST /api/v1/servers", (*call).serverAdd)
	admin("PUT /api/v1/servers/main", (*call).serverMain)
	admin("PUT /api/v1/servers/{id}", (*call).serverUpdate)
	admin("DELETE /api/v1/servers/{id}", (*call).serverDelete)

	admin("GET /api/v1/archive", (*call).archiveStatus)
	admin("POST /api/v1/archive/verify", (*call).archiveVerify)
	admin("POST /api/v1/archive/export", (*call).archiveExport)

	admin("GET /api/v1/users", (*call).userList)
	admin("POST /api/v1/users", (*call).userCreate)
	admin("PUT /api/v1/users/{id}", (*call).userUpdate)
	admin("DELETE /api/v1/users/{id}", (*call).userDelete)
	user("GET /api/v1/api-keys", (*call).keyList)
	person("POST /api/v1/api-keys", (*call).keyCreate)
	person("DELETE /api/v1/api-keys/{id}", (*call).keyDelete)
	admin("GET /api/v1/blocks", (*call).blockList)
	admin("POST /api/v1/blocks", (*call).blockCreate)
	admin("DELETE /api/v1/blocks/{id}", (*call).blockDelete)
	admin("GET /api/v1/settings", (*call).settingsGet)
	admin("PUT /api/v1/settings/{section}", (*call).settingsPut)
	admin("GET /api/v1/system", (*call).system)
	admin("GET /api/v1/backups", (*call).backupList)
	admin("POST /api/v1/backups", (*call).backupNow)
	admin("DELETE /api/v1/backups/{id}", noKey((*call).backupRemove))
	admin("POST /api/v1/backups/{id}/download", noKey((*call).backupTicket))
	admin("GET /api/v1/backups/download/{ticket}", noKey((*call).backupDownload))
	admin("PUT /api/v1/system/engine-update", (*call).engineUpdatePut)
	admin("GET /api/v1/audit", (*call).auditList)
	mux.HandleFunc("/api/", s.wrap(func(*call) error { return errNotFound }))
	mux.HandleFunc("GET /licenses/rootstation.txt", text("/LICENSE"))
	mux.HandleFunc("GET /licenses/third-party.txt", text("/THIRD_PARTY_LICENSES"))
	mux.Handle("/", s.spa())
	return securityHeaders(mux)
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "same-origin")
		h.Set("Content-Security-Policy", "default-src 'self'; img-src 'self' data: https:; style-src 'self' 'unsafe-inline'; frame-src https: http:; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		if r.Header.Get("X-Forwarded-Proto") == "https" {
			h.Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

// text serves a file that the image contains, such as the licences.
func text(file string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		http.ServeFile(w, r, file)
	}
}

// spa serves the built interface; unknown paths get index.html.
func (s *Server) spa() http.Handler {
	files := http.FileServerFS(s.web)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := strings.TrimPrefix(r.URL.Path, "/")
		if st, err := fs.Stat(s.web, p); p != "" && err == nil && !st.IsDir() {
			if strings.HasPrefix(p, "assets/") { // names contain a content hash
				w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
			}
			files.ServeHTTP(w, r)
			return
		}
		if strings.HasPrefix(p, "assets/") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		http.ServeFileFS(w, r, s.web, "index.html")
	})
}

// housekeeping deletes what has expired.
func (s *Server) housekeeping(ctx context.Context) {
	t := time.NewTicker(time.Hour)
	defer t.Stop()
	for {
		set, err := s.settings(ctx)
		if err == nil {
			for _, q := range []struct {
				sql  string
				args []any
			}{
				{`DELETE FROM sessions WHERE expires_at < now()`, nil},
				{`DELETE FROM api_keys WHERE expires_at < now()`, nil},
				{`DELETE FROM ip_blocks WHERE expires_at < now()`, nil},
				{`DELETE FROM archive_witness WHERE coalesce(closed_at, seen_at) < now() - interval '3 years'`, nil},
				{`DELETE FROM audit_log WHERE at < now() - make_interval(days => $1)`, []any{set.Retention.AuditDays}},
			} {
				if _, err = s.db.Exec(ctx, q.sql, q.args...); err != nil {
					break
				}
			}
		}
		if err != nil && ctx.Err() == nil {
			slog.Error("housekeeping", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
