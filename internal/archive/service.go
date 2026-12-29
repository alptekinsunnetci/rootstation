package archive

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/cluster"
	"rootstation.com/broadcast-server/internal/events"
)

// Settings come from the panel. They are stored encrypted with the archive key.
type Settings struct {
	Enabled       bool   `json:"enabled"`
	RetentionDays int    `json:"retention_days"`
	TSAURL        string `json:"tsa_url"`
	TSAUser       string `json:"tsa_user"`
	TSAPassword   string `json:"tsa_password"`
	Edges         []Edge `json:"edges,omitempty"`
}

// Edge is another server whose records are archived here.
type Edge struct {
	ID string `json:"id"`
	cluster.Peer
}

type Config struct {
	Dir       string
	Key       []byte
	Location  *time.Location
	Socket    string // engine API
	Video     string // the same of the video service; empty: not installed
	NTPServer string // empty turns the clock check off
	Token     string // the panel authenticates with it
	Roots     *x509.CertPool
}

// Service copies records from the engine into the archive, closes a file
// every day, has it stamped and deletes it at the end of its legal period.
type Service struct {
	cfg    Config
	store  *Store
	engine *http.Client // on this server
	video  *http.Client // nil: not installed
	edges  map[Edge]*http.Client
	silent map[string]time.Time // last contact with each edge, guarded by mu
	quiet  time.Time            // last contact with the video service, guarded by mu

	runMu   sync.Mutex // one step at a time
	expired time.Time  // last look for expired files
	mu      sync.Mutex // guards the fields below
	set     Settings
	status  Status
	retry   time.Time
	wait    time.Duration
	poke    chan struct{}
}

// Status is shown in the panel.
type Status struct {
	Enabled      bool       `json:"enabled"`
	LastRead     time.Time  `json:"last_read,omitzero"` // last contact with the engine
	EngineError  string     `json:"engine_error,omitempty"`
	WriteError   string     `json:"write_error,omitempty"`
	StampError   string     `json:"stamp_error,omitempty"`
	StampRetry   time.Time  `json:"stamp_retry,omitzero"`
	Unstamped    int        `json:"unstamped"`
	ClockOffset  float64    `json:"clock_offset_seconds"`
	ClockChecked time.Time  `json:"clock_checked,omitzero"`
	ClockError   string     `json:"clock_error,omitempty"`
	LastDeleted  []string   `json:"last_deleted,omitempty"`
	DeletedAt    time.Time  `json:"deleted_at,omitzero"`
	OpenDay      string     `json:"open_day,omitempty"`
	OpenFile     string     `json:"open_file,omitempty"`
	OpenRecords  int64      `json:"open_records"`
	Files        []FileInfo `json:"files"`
	CheckedAt    time.Time  `json:"checked_at,omitzero"` // last look at the content of all files
	CheckFailed  bool       `json:"check_failed"`
	Warnings     []string   `json:"warnings"` // codes, translated by the panel
}

type FileInfo struct {
	File    string    `json:"file"`
	Closed  time.Time `json:"closed"`
	Records int64     `json:"records"`
	SHA256  string    `json:"sha256"`
	Size    int64     `json:"size"`
	// Manifest lets the panel notice a manifest that was replaced later.
	Manifest string `json:"manifest_sha256"`
	Stamped  bool   `json:"stamped"`
}

func socketClient(path string) *http.Client {
	return &http.Client{Timeout: time.Minute, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", path)
	}}}
}

func NewService(cfg Config) (*Service, error) {
	st, err := OpenStore(cfg.Dir, cfg.Key, cfg.Location)
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg, store: st, poke: make(chan struct{}, 1), set: Settings{RetentionDays: 365},
		engine: socketClient(cfg.Socket)}
	if cfg.Video != "" {
		s.video = socketClient(cfg.Video)
	}
	if b, err := os.ReadFile(s.settingsPath()); err == nil {
		n := st.aead.NonceSize()
		if len(b) < n {
			return nil, errors.New("settings are damaged")
		}
		plain, err := st.aead.Open(nil, b[:n], b[n:], []byte("settings"))
		if err != nil {
			return nil, errors.New("settings do not open: is this the right archive key?")
		}
		if err := json.Unmarshal(plain, &s.set); err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

func (s *Service) settingsPath() string { return filepath.Join(s.cfg.Dir, "settings.bin") }

// Apply stores new settings.
func (s *Service) Apply(n Settings) error {
	if n.RetentionDays < 365 || n.RetentionDays > 730 {
		return errors.New("records are kept for 365 to 730 days")
	}
	b, err := json.Marshal(n)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if reflect.DeepEqual(n, s.set) {
		return nil
	}
	if err := writeFile(s.settingsPath(), seal(s.store, b)); err != nil {
		return err
	}
	s.set, s.retry, s.wait = n, time.Time{}, 0
	select {
	case s.poke <- struct{}{}:
	default:
	}
	return nil
}

func (s *Service) settings() Settings {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.set
}

func (s *Service) note(fn func(st *Status)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.status)
}

func text(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// verify checks the content of all files and remembers the result.
func (s *Service) verify() ([]Result, error) {
	res, err := s.store.Verify(s.cfg.Roots, time.Now())
	failed := err != nil
	for i := range res {
		failed = failed || len(res[i].Problems) > 0
	}
	s.note(func(st *Status) { st.CheckedAt, st.CheckFailed = time.Now(), failed })
	return res, err
}

// checkEvery is long, because a year of records can be a lot to read.
const checkEvery = 7 * 24 * time.Hour

// Run works until ctx ends.
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(2 * time.Second)
	defer t.Stop()
	var clock time.Time
	check := time.NewTimer(time.Hour)
	defer check.Stop()
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-check.C:
				if _, err := s.verify(); err != nil {
					slog.Error("archive: weekly check failed", "err", err)
				}
				check.Reset(checkEvery)
			}
		}
	}()
	for {
		if now := time.Now(); s.cfg.NTPServer != "" && s.settings().Enabled && now.Sub(clock) > time.Hour {
			clock = now
			go s.checkClock()
		}
		s.step(ctx, time.Now())
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.poke:
		}
	}
}

func (s *Service) step(ctx context.Context, now time.Time) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	set := s.settings()
	if set.Enabled {
		s.pull(ctx, now)
		s.pullEdges(ctx, set.Edges, now)
	}
	if day := s.store.OpenDay(); day != "" && (!set.Enabled || day != now.In(s.cfg.Location).Format(time.DateOnly)) {
		err := s.store.Close(now)
		if err != nil {
			slog.Error("archive: closing the daily file failed", "err", err)
		}
		s.note(func(st *Status) { st.WriteError = text(err) })
	}
	s.stamp(ctx, now)
	if now.Sub(s.expired) < time.Hour {
		return
	}
	s.expired = now
	deleted, err := s.store.Expire(now, time.Duration(set.RetentionDays)*24*time.Hour)
	if err != nil {
		slog.Error("archive: deleting expired files failed", "err", err)
	}
	if len(deleted) > 0 {
		slog.Info("archive: expired files deleted", "files", deleted)
		s.note(func(st *Status) { st.LastDeleted, st.DeletedAt = deleted, now })
	}
}

// pull copies everything the engine has. The engine deletes a record only
// after the acknowledgement, which is sent when it is safely on disk here.
func (s *Service) pull(ctx context.Context, now time.Time) {
	err := s.pullFrom(ctx, s.engine, "", now)
	s.note(func(st *Status) {
		st.EngineError = text(err)
		if err == nil {
			st.LastRead = now
		}
	})
	if s.video == nil {
		return
	}
	err = s.pullFrom(ctx, s.video, videoSource, now)
	s.mu.Lock()
	defer s.mu.Unlock()
	if err == nil || s.quiet.IsZero() {
		s.quiet = now
	}
}

// videoSource is the name of the video service among the servers. None of them
// can have it.
const videoSource = "+video"

// pullEdges does the same for the other servers of a cluster.
func (s *Service) pullEdges(ctx context.Context, list []Edge, now time.Time) {
	s.mu.Lock()
	clients, silent := map[Edge]*http.Client{}, map[string]time.Time{}
	for _, x := range list {
		if clients[x] = s.edges[x]; clients[x] == nil {
			clients[x] = x.Client(20 * time.Second)
		}
		if silent[x.ID] = s.silent[x.ID]; silent[x.ID].IsZero() {
			silent[x.ID] = now
		}
	}
	s.edges, s.silent = clients, silent
	s.mu.Unlock()
	var wg sync.WaitGroup // one that does not answer must not hold up the others
	for x, c := range clients {
		wg.Go(func() {
			err := s.pullFrom(ctx, c, x.ID, now)
			s.mu.Lock()
			defer s.mu.Unlock()
			if err == nil {
				s.silent[x.ID] = now
			}
		})
	}
	wg.Wait()
}

func (s *Service) pullFrom(ctx context.Context, c *http.Client, source string, now time.Time) error {
	for ctx.Err() == nil {
		after := s.store.Cursor(source)
		b, next, err := fetch(ctx, c, after)
		if err != nil {
			return err
		}
		if len(b) > 0 {
			err := s.store.Append(source, b, next, now)
			s.note(func(st *Status) { st.WriteError = text(err) })
			if err != nil {
				slog.Error("archive: records not written, the engine keeps them", "err", err)
				return nil
			}
		}
		if len(b) == 0 {
			if after != (events.Cursor{}) {
				ack(ctx, c, after)
			}
			return nil
		}
	}
	return ctx.Err()
}

func fetch(ctx context.Context, cl *http.Client, after events.Cursor) ([]byte, events.Cursor, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://engine/v1/spool/access?after="+after.String(), nil)
	if err != nil {
		return nil, after, err
	}
	r, err := cl.Do(req)
	if err != nil {
		return nil, after, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, after, err
	}
	if r.StatusCode != http.StatusOK {
		return nil, after, fmt.Errorf("engine answered %s", r.Status)
	}
	next, err := events.ParseCursor(r.Header.Get("X-Cursor"))
	return b, next, err
}

func ack(ctx context.Context, cl *http.Client, c events.Cursor) {
	req, err := http.NewRequestWithContext(ctx, "POST", "http://engine/v1/spool/access/ack?consumer=archive5651&cursor="+url.QueryEscape(c.String()), nil)
	if err != nil {
		return
	}
	if r, err := cl.Do(req); err == nil {
		r.Body.Close()
	}
}

// stamp gets timestamps for closed files that have none. While the service
// is unreachable it tries again after 1 minute, then up to once an hour.
func (s *Service) stamp(ctx context.Context, now time.Time) {
	set := s.settings()
	s.mu.Lock()
	early := now.Before(s.retry)
	s.mu.Unlock()
	if set.TSAURL == "" || early {
		return
	}
	names, err := s.store.names()
	if err != nil {
		return
	}
	for _, n := range names {
		if _, err := os.Stat(s.store.path(n, stampSuffix)); err == nil {
			continue
		}
		_, raw, err := s.store.manifest(n)
		if err != nil {
			continue
		}
		token, err := requestStamp(ctx, set.TSAURL, set.TSAUser, set.TSAPassword, raw)
		if err == nil {
			err = writeFile(s.store.path(n, stampSuffix), token)
		}
		s.mu.Lock()
		s.status.StampError = text(err)
		if err != nil {
			s.wait = min(max(2*s.wait, time.Minute), time.Hour)
			s.retry = now.Add(s.wait)
		} else {
			s.wait, s.retry = 0, time.Time{}
		}
		s.status.StampRetry = s.retry
		s.mu.Unlock()
		if err != nil {
			slog.Warn("archive: no timestamp, trying again later", "file", n, "err", err)
			return
		}
	}
}

func (s *Service) checkClock() {
	off, err := ntpOffset(s.cfg.NTPServer)
	s.note(func(st *Status) {
		st.ClockChecked, st.ClockError = time.Now(), text(err)
		if err == nil {
			st.ClockOffset = off.Seconds()
		}
	})
}

// ntpOffset asks an NTP server how far this computer's clock is off (RFC 4330).
func ntpOffset(server string) (time.Duration, error) {
	if _, _, err := net.SplitHostPort(server); err != nil {
		server = net.JoinHostPort(server, "123")
	}
	c, err := net.DialTimeout("udp", server, 5*time.Second)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	q := make([]byte, 48)
	q[0] = 4<<3 | 3 // version 4, client
	sent := time.Now()
	binary.BigEndian.PutUint64(q[40:], ntpTime(sent))
	if _, err := c.Write(q); err != nil {
		return 0, err
	}
	b := make([]byte, 128)
	n, err := c.Read(b)
	if err != nil {
		return 0, err
	}
	got := sent.Add(time.Since(sent)) // monotonic
	if n < 48 || b[0]&7 != 4 || b[1] == 0 || b[1] > 15 || !bytes.Equal(b[24:32], q[40:48]) {
		return 0, errors.New("unusable answer from the time server")
	}
	at := func(o int) time.Time {
		v := binary.BigEndian.Uint64(b[o:])
		return time.Unix(int64(v>>32)-2208988800, int64(v&0xffffffff)*1e9>>32)
	}
	// Positive means that this computer's clock is ahead.
	return -(at(32).Sub(sent.Round(0)) + at(40).Sub(got.Round(0))) / 2, nil
}

func ntpTime(t time.Time) uint64 {
	return uint64(t.Unix()+2208988800)<<32 | uint64(t.Nanosecond())<<32/1e9
}

// Status collects the state and the resulting warnings.
func (s *Service) Status() (*Status, error) {
	names, err := s.store.names()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	st := s.status
	set := s.set
	s.mu.Unlock()
	st.Enabled, st.Files, st.Warnings = set.Enabled, []FileInfo{}, []string{}
	st.OpenDay = s.store.OpenDay()
	s.store.mu.Lock()
	st.OpenFile, st.OpenRecords = s.store.name, s.store.records
	if s.store.f == nil {
		st.OpenFile, st.OpenRecords = "", 0
	}
	s.store.mu.Unlock()
	damaged, newest, untrusted := false, false, false
	for i := len(names) - 1; i >= 0; i-- {
		m, raw, err := s.store.manifest(names[i])
		if err != nil {
			damaged = damaged || !errors.Is(err, os.ErrNotExist) || i < len(names)-1
			continue
		}
		f := FileInfo{File: m.File, Closed: m.Closed, Records: m.Records, SHA256: m.SHA256, Manifest: hexSHA(raw)}
		if fi, err := os.Stat(s.store.path(names[i], logSuffix)); err == nil {
			f.Size = fi.Size()
		} else {
			damaged = true
		}
		if token, err := os.ReadFile(s.store.path(names[i], stampSuffix)); err == nil {
			f.Stamped = true
			if !newest {
				newest = true
				c, err := checkStamp(token, raw, s.cfg.Roots)
				untrusted = err != nil || !c.Trusted
			}
		} else {
			st.Unstamped++
		}
		st.Files = append(st.Files, f)
	}
	warn := func(on bool, code string) {
		if on {
			st.Warnings = append(st.Warnings, code)
		}
	}
	warn(damaged || st.CheckFailed, "file_missing")
	if set.Enabled {
		warn(set.TSAURL == "", "no_timestamp_service")
		warn(st.StampError != "", "timestamp_failed")
		warn(untrusted, "timestamp_untrusted")
		warn(st.EngineError != "" && time.Since(st.LastRead) > 5*time.Minute, "engine_unreachable")
		s.mu.Lock()
		late := false
		for _, t := range s.silent {
			late = late || time.Since(t) > 5*time.Minute
		}
		gone := s.video != nil && !s.quiet.IsZero() && time.Since(s.quiet) > 5*time.Minute
		s.mu.Unlock()
		warn(late, "edge_unreachable")
		warn(gone, "video_unreachable")
		warn(st.WriteError != "", "write_failed")
		warn(st.ClockError == "" && (st.ClockOffset > 1 || st.ClockOffset < -1), "clock_off")
		warn(st.ClockError != "", "clock_unchecked")
	}
	return &st, nil
}

// Export writes a package. The current file is closed first, so that its
// records also have a checksum and stamp. It matters for older periods too:
// a connection from then may have ended today.
func (s *Service) Export(ctx context.Context, w io.Writer, q Query) (int, error) {
	now := time.Now()
	s.runMu.Lock()
	if s.settings().Enabled {
		s.pull(ctx, now)
		s.pullEdges(ctx, s.settings().Edges, now)
	}
	var err error
	if s.store.OpenDay() != "" {
		if err = s.store.Close(now); err == nil {
			s.stamp(ctx, now)
		}
	}
	s.runMu.Unlock()
	if err != nil {
		return 0, err
	}
	return s.store.Export(w, q, now)
}

// Handler is the API for the panel.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	answer := func(w http.ResponseWriter, v any, err error) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			v = map[string]string{"error": err.Error()}
		}
		json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("PUT /settings", func(w http.ResponseWriter, r *http.Request) {
		var n Settings
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&n)
		if err == nil {
			err = s.Apply(n)
		}
		answer(w, map[string]bool{"ok": true}, err)
	})
	mux.HandleFunc("GET /status", func(w http.ResponseWriter, r *http.Request) {
		st, err := s.Status()
		answer(w, st, err)
	})
	mux.HandleFunc("POST /verify", func(w http.ResponseWriter, r *http.Request) {
		res, err := s.verify()
		answer(w, res, err)
	})
	mux.HandleFunc("POST /export", func(w http.ResponseWriter, r *http.Request) {
		var q Query
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&q); err != nil {
			answer(w, nil, err)
			return
		}
		f, err := os.CreateTemp(s.cfg.Dir, "export-*.tmp") // a failure must not look like a complete package
		if err != nil {
			answer(w, nil, err)
			return
		}
		defer f.Close()
		os.Remove(f.Name()) // it is not encrypted, so it must not survive a crash
		n, err := s.Export(r.Context(), f, q)
		if err != nil {
			answer(w, nil, err)
			return
		}
		f.Seek(0, io.SeekStart)
		w.Header().Set("Content-Type", "application/zip")
		w.Header().Set("X-Records", fmt.Sprint(n))
		io.Copy(w, f)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			io.WriteString(w, "ok\n")
			return
		}
		want := "Bearer " + s.cfg.Token
		if s.cfg.Token == "" || subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
