package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/engine"
	"rootstation.com/broadcast-server/internal/media"
	"rootstation.com/broadcast-server/internal/video"
	"rootstation.com/broadcast-server/internal/videolink"
)

func TestMain(m *testing.M) {
	if os.Getenv("PANEL_TEST_LOG") == "" {
		slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	}
	os.Exit(m.Run())
}

type env struct {
	t      *testing.T
	panel  *Server
	engine *engine.Engine
	url    string
	dir    string
}

// newEnv starts panel, engine and media service against a fresh database.
// Set RSBS_TEST_DB to a PostgreSQL server, e.g. postgres://postgres:test@pg/
func newEnv(t *testing.T, prepare ...func(mediaDir string)) *env {
	t.Helper()
	base := os.Getenv("RSBS_TEST_DB")
	if base == "" {
		t.Skip("RSBS_TEST_DB is not set")
	}
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, base+"postgres")
	if err != nil {
		t.Fatal(err)
	}
	name := "t_" + randomToken(12)
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		admin.Exec(ctx, "DROP DATABASE "+name+" WITH (FORCE)")
		admin.Close(ctx)
	})

	dir := t.TempDir()
	mediaDir := filepath.Join(dir, "media")
	for _, f := range prepare {
		f(mediaDir)
	}
	ec := &config.Engine{Listen: []string{"127.0.0.1:0"}, ClusterListen: []string{"127.0.0.1:0"}, InternalSocket: filepath.Join(dir, "e.sock"), DataDir: filepath.Join(dir, "engine"), FallbackDir: filepath.Join(mediaDir, "fallback"), GeoDir: filepath.Join(mediaDir, "geo"),
		VideoDir: filepath.Join(dir, "v"), RTMPListen: []string{"127.0.0.1:0"}}
	if err := ec.SetDefaults("/"); err != nil {
		t.Fatal(err)
	}
	e, err := engine.New(ec)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	vs, err := video.New(video.Config{ServerID: "srv1", DataDir: filepath.Join(dir, "video"), RunDir: ec.VideoDir, FilesDir: ec.FallbackDir, GeoDir: ec.GeoDir})
	if err != nil {
		t.Fatal(err)
	}
	if err := vs.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(vs.Close)
	ms := httptest.NewServer(media.New(mediaDir, 1).Handler())
	t.Cleanup(ms.Close)

	s, err := New(ctx, Config{DatabaseURL: base + name, EngineSocket: ec.InternalSocket, VideoSocket: filepath.Join(ec.VideoDir, videolink.ControlSocket), DataDir: filepath.Join(dir, "panel"), MediaDir: mediaDir,
		MediaURL: ms.URL, ServerID: "srv1", SetupCode: "kurulum"}, fstest.MapFS{"index.html": {Data: []byte("<html>panel")}})
	if err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithCancel(ctx)
	done := make(chan struct{}, 4)
	go func() { s.videoLoop(run); done <- struct{}{} }()
	go func() { s.edgeLoop(run); done <- struct{}{} }()
	go func() { s.syncLoop(run); done <- struct{}{} }()
	go func() { s.filesLoop(run); done <- struct{}{} }()
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(func() {
		srv.Close()
		cancel()
		for range cap(done) {
			<-done
		}
		s.db.Close()
	})
	return &env{t, s, e, srv.URL, dir}
}

type client struct {
	*env
	http *http.Client
	key  string
	from string // address, as the engine's proxy reports it
}

func (c *client) request(method, path string, body io.Reader) *http.Request {
	req, _ := http.NewRequest(method, c.url+"/api/v1"+path, body)
	if c.key != "" {
		req.Header.Set("Authorization", "Bearer "+c.key)
	} else {
		req.Header.Set("X-Requested-With", "rsbs")
	}
	if c.from != "" {
		req.Header.Set("X-Forwarded-For", c.from)
	}
	return req
}

// status sends a request and returns only the status; safe in goroutines.
func (c *client) status(method, path string, body any) int {
	b, _ := json.Marshal(body)
	r, err := c.http.Do(c.request(method, path, bytes.NewReader(b)))
	if err != nil {
		return 0
	}
	r.Body.Close()
	return r.StatusCode
}

func (e *env) client() *client {
	jar, _ := cookiejar.New(nil)
	return &client{env: e, http: &http.Client{Jar: jar}}
}

// do sends a request, checks the status and decodes the answer into out.
func (c *client) do(method, path string, body any, want int, out any) string {
	c.t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case []byte:
		r = bytes.NewReader(b)
	default:
		j, _ := json.Marshal(b)
		r = bytes.NewReader(j)
	}
	resp, err := c.http.Do(c.request(method, path, r))
	if err != nil {
		c.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != want {
		c.t.Fatalf("%s %s: %d, want %d: %s", method, path, resp.StatusCode, want, b)
	}
	if out != nil {
		if err := json.Unmarshal(b, out); err != nil {
			c.t.Fatal(err)
		}
	}
	return string(b)
}

type m = map[string]any

const pass = "uzun-bir-sifre"

func (e *env) setup() *client {
	c := e.client()
	c.do("POST", "/setup", m{"code": "kurulum", "email": "Admin@Test.local", "password": pass}, 200, nil)
	return c
}

func (e *env) eventually(what string, f func() bool) {
	e.t.Helper()
	for end := time.Now().Add(15 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if f() {
			return
		}
	}
	e.t.Fatal("timeout: ", what)
}

func TestSetupLoginAndSecondFactor(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.client()
	c.do("GET", "/me", nil, 401, nil)
	c.do("POST", "/setup", m{"code": "yanlis", "email": "a@b.co", "password": pass}, 403, nil)
	c.do("POST", "/setup", m{"code": "kurulum", "email": "a@b.co", "password": "kisa"}, 400, nil)
	a := e.setup()
	c.do("POST", "/setup", m{"code": "kurulum", "email": "x@b.co", "password": pass}, 409, nil)
	c.do("POST", "/login", m{"email": "admin@test.local", "password": "yanlis-sifre"}, 401, nil)
	c.do("POST", "/login", m{"email": "admin@test.local", "password": pass}, 200, nil)

	var start struct{ Secret, QR string }
	a.do("POST", "/me/totp", nil, 200, &start)
	if !strings.HasPrefix(start.QR, "data:image/png;base64,") {
		t.Fatal(start.QR)
	}
	step := time.Now().Unix() / totpStep
	code, _ := totpCode(start.Secret, step)
	a.do("PUT", "/me/totp", m{"code": "000000"}, 400, nil)
	var rec struct {
		Codes []string `json:"recovery_codes"`
	}
	a.do("PUT", "/me/totp", m{"code": code}, 200, &rec)

	n := e.client()
	if b := n.do("POST", "/login", m{"email": "admin@test.local", "password": pass}, 401, nil); !strings.Contains(b, "totp_required") {
		t.Fatal(b)
	}
	if b := n.do("POST", "/login", m{"email": "admin@test.local", "password": pass, "code": code}, 401, nil); !strings.Contains(b, "totp_wrong") {
		t.Fatal("a used code must not work twice:", b)
	}
	next, _ := totpCode(start.Secret, step+1)
	n.do("POST", "/login", m{"email": "admin@test.local", "password": pass, "code": next}, 200, nil)
	n.do("POST", "/login", m{"email": "admin@test.local", "password": pass, "code": strings.ToUpper(rec.Codes[0])}, 200, nil)
	n.do("POST", "/login", m{"email": "admin@test.local", "password": pass, "code": rec.Codes[0]}, 401, nil)

	// A password change ends other sessions and the keys.
	var key struct{ Key string }
	a.do("POST", "/api-keys", m{"name": "anahtar"}, 201, &key)
	k := &client{env: e, http: http.DefaultClient, key: key.Key}
	k.do("GET", "/me", nil, 200, nil)
	a.do("PUT", "/me/password", m{"current": pass, "new": "yepyeni-bir-sifre"}, 204, nil)
	k.do("GET", "/me", nil, 401, nil)
	n.do("GET", "/me", nil, 401, nil)
	a.do("GET", "/me", nil, 200, nil)
	a.do("DELETE", "/me/totp", m{"password": "yepyeni-bir-sifre"}, 204, nil)

	// Requests from other sites lack the header.
	req, _ := http.NewRequest("POST", e.url+"/api/v1/logout", nil)
	if r, err := a.http.Do(req); err != nil || r.StatusCode != 403 {
		t.Fatal(err, r.Status)
	}
	for range 12 {
		req, _ := http.NewRequest("POST", e.url+"/api/v1/login", strings.NewReader(`{"email":"admin@test.local","password":"x"}`))
		r, _ := c.http.Do(req)
		if r.StatusCode == 429 {
			return
		}
	}
	t.Fatal("login attempts are not limited")
}

func TestLoginLimits(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.panel.cfg.SetupCode = ""
	c := e.client()
	c.do("POST", "/setup", m{"code": " ", "email": "a@b.co", "password": pass}, 403, nil)
	e.panel.cfg.SetupCode = "kurulum"
	a := e.setup()
	from := func(ip string) *client { x := e.client(); x.from = ip; return x }

	// Parallel attempts gain nothing, and an own login does not reset the count.
	a.do("POST", "/users", m{"email": "o@test.local", "password": pass, "role": "owner"}, 201, nil)
	var tried atomic.Int32
	var wg sync.WaitGroup
	for range 40 {
		wg.Go(func() {
			if s := from("192.0.2.1").status("POST", "/login", m{"email": "admin@test.local", "password": "tahmin"}); s == 401 {
				tried.Add(1)
			} else if s != 429 && s != 503 {
				t.Error(s)
			}
		})
	}
	wg.Wait()
	if n := tried.Load(); n != 10 {
		t.Fatal("passwords tried:", n)
	}
	from("192.0.2.1").do("POST", "/login", m{"email": "o@test.local", "password": pass}, 200, nil)
	from("192.0.2.1").do("POST", "/login", m{"email": "admin@test.local", "password": pass}, 429, nil)
	from("192.0.2.2").do("POST", "/login", m{"email": "admin@test.local", "password": pass}, 200, nil)

	var sec struct{ Secret string }
	a.do("POST", "/me/totp", nil, 200, &sec)
	code, _ := totpCode(strings.ToLower(sec.Secret), time.Now().Unix()/totpStep)
	a.do("PUT", "/me/totp", m{"code": code}, 200, nil)
	for i := range 10 {
		from(fmt.Sprintf("192.0.2.%d", 10+i)).do("POST", "/login", m{"email": "admin@test.local", "password": pass, "code": "000000"}, 401, nil)
	}
	from("192.0.2.30").do("POST", "/login", m{"email": "admin@test.local", "password": pass, "code": "000000"}, 429, nil)
	if b := a.do("GET", "/audit", nil, 200, nil); strings.Count(b, "wrong_code") != 10 {
		t.Fatal(b)
	}
}

func TestAccountRules(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.setup()
	var me user
	a.do("GET", "/me", nil, 200, &me)
	own := fmt.Sprintf("/users/%d", me.ID)
	in := func(role string, more m) m {
		x := m{"email": role + "2@test.local", "role": role}
		for k, v := range more {
			x[k] = v
		}
		return x
	}
	// A stolen session must not be enough for a new password.
	for _, x := range []m{{"password": pass + "x"}, {"reset_totp": true}} {
		if b := a.do("PUT", own, in("admin", x), 400, nil); !strings.Contains(b, "own_password") {
			t.Fatal(b)
		}
	}
	var key struct{ Key string }
	a.do("POST", "/api-keys", m{"name": "otomasyon"}, 201, &key)
	k := e.client()
	k.key = key.Key
	var owner, admin struct{ ID int64 }
	k.do("POST", "/users", in("admin", m{"password": pass}), 403, nil)
	k.do("POST", "/users", in("owner", m{"password": pass}), 201, &owner)
	a.do("POST", "/users", in("admin", m{"password": pass}), 201, &admin)
	k.do("PUT", fmt.Sprintf("/users/%d", owner.ID), in("admin", nil), 403, nil)
	k.do("PUT", fmt.Sprintf("/users/%d", owner.ID), in("owner", m{"reset_totp": true}), 403, nil)
	k.do("PUT", fmt.Sprintf("/users/%d", owner.ID), in("owner", nil), 204, nil)
	k.do("PUT", fmt.Sprintf("/users/%d", admin.ID), in("owner", m{"password": pass}), 403, nil)
	k.do("DELETE", fmt.Sprintf("/users/%d", admin.ID), nil, 403, nil)
	k.do("DELETE", fmt.Sprintf("/users/%d", owner.ID), nil, 204, nil)
	a.do("DELETE", fmt.Sprintf("/users/%d", admin.ID), nil, 204, nil)
}

func TestStationLifecycleReachesEngine(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.setup()
	var made struct {
		Password string `json:"source_password"`
	}
	a.do("POST", "/stations", m{"id": "Radyo 1"}, 400, nil)
	a.do("POST", "/stations", m{"id": "radyo1", "name": "Radyo Bir", "quotas": m{"max_mounts": 2, "max_bitrate_kbps": 192, "max_listeners": 5}}, 201, &made)
	a.do("POST", "/stations", m{"id": "radyo1"}, 409, nil)
	a.do("POST", "/stations", m{"id": "radyo2"}, 201, nil)
	pub := "http://" + e.engine.Addr()
	source := func(pw string) int {
		req, _ := http.NewRequest("PUT", pub+"/radyo1/canli", strings.NewReader(""))
		req.SetBasicAuth("source", pw)
		req.Header.Set("Content-Type", "audio/webm") // 415 proves that the password was right
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	e.eventually("station on engine", func() bool { return source(made.Password) == 415 })
	old := made.Password
	a.do("POST", "/stations/radyo1/password", nil, 200, &made)
	e.eventually("new password", func() bool { return source(made.Password) == 415 && source(old) == 401 })

	a.do("POST", "/stations/radyo1/mounts", m{"name": "yedek", "hold_seconds": 5, "give_up_seconds": 30}, 201, nil)
	a.do("POST", "/stations/radyo1/mounts", m{"name": "uc"}, 409, nil)
	a.do("PUT", "/stations/radyo1/mounts/canli", m{"alias": "radyo2", "fallback_mount": "yedek"}, 409, nil) // taken by radyo2's mount
	a.do("PUT", "/stations/radyo1/mounts/canli", m{"alias": "radyo1", "fallback_mount": "yok"}, 400, nil)
	a.do("PUT", "/stations/radyo1/mounts/canli", m{"alias": "radyo1", "fallback_mount": "yedek", "hold_seconds": 5, "give_up_seconds": 30, "use_backup_file": true}, 204, nil)
	a.do("DELETE", "/stations/radyo1/mounts/yedek", nil, 204, nil)
	a.do("DELETE", "/stations/radyo1/mounts/canli", nil, 409, nil)
	var s station
	if a.do("GET", "/stations/radyo1", nil, 200, &s); s.Mounts[0].FallbackMount != "" || s.Quotas.MaxListeners != 5 {
		t.Fatalf("%+v", s)
	}
	if b := a.do("GET", "/stations/radyo1", nil, 200, nil); strings.Contains(b, "argon2") {
		t.Fatal("password hash in the answer")
	}
	q := m{"max_mounts": 2, "max_bitrate_kbps": 192, "max_listeners": 5}
	a.do("PUT", "/stations/radyo1/admin", m{"quotas": q, "renditions": []int{33}}, 400, nil)
	a.do("PUT", "/stations/radyo1/admin", m{"quotas": q, "renditions": []int{48, 96}}, 204, nil)
	if a.do("GET", "/stations/radyo1", nil, 200, &s); len(s.Renditions) != 2 {
		t.Fatal(s.Renditions)
	}
	snap, err := e.panel.buildSnapshot(t.Context(), e.panel.db)
	if err != nil || len(snap.Stations[0].Renditions) != 2 {
		t.Fatal(err, snap)
	}
	prof := a.do("GET", "/stations/radyo1/profile", nil, 200, nil)
	if !strings.Contains(prof, `"/radyo1/canli"`) || strings.Contains(prof, made.Password) {
		t.Fatal(prof)
	}
	a.do("DELETE", "/stations/radyo1", nil, 204, nil)
	e.eventually("station gone", func() bool { return source(made.Password) == 404 })
	if b := a.do("POST", "/stations", m{"id": "radyo1"}, 409, nil); !strings.Contains(b, "station_id_used") {
		t.Fatal(b)
	}

	audit := a.do("GET", "/audit", nil, 200, nil)
	for _, w := range []string{"setup", "station_created", "source_password_reset", "mount_deleted", "station_deleted", "admin@test.local"} {
		if !strings.Contains(strings.ToLower(audit), w) {
			t.Errorf("audit log lacks %q", w)
		}
	}
	if strings.Contains(audit, made.Password) || strings.Contains(audit, old) {
		t.Fatal("password in audit log")
	}
}

func TestOwnerSeesOnlyOwnStations(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.setup()
	a.do("POST", "/stations", m{"id": "benim"}, 201, nil)
	a.do("POST", "/stations", m{"id": "baska"}, 201, nil)
	var made struct{ ID int64 }
	a.do("POST", "/users", m{"email": "sahip@test.local", "password": pass, "role": "owner", "stations": []string{"benim"}}, 201, &made)
	a.do("POST", "/users", m{"email": "SAHIP@test.local", "password": pass, "role": "owner"}, 409, nil)
	a.do("POST", "/users", m{"email": "x@test.local", "password": pass, "role": "reseller"}, 400, nil)
	o := e.client()
	seen := func() (last map[string]bool) {
		var users []struct {
			Email     string     `json:"email"`
			LastLogin *time.Time `json:"last_login"`
		}
		a.do("GET", "/users", nil, 200, &users)
		last = map[string]bool{}
		for _, u := range users {
			last[u.Email] = u.LastLogin != nil && time.Since(*u.LastLogin) < time.Minute
		}
		return last
	}
	if s := seen(); len(s) != 2 || s["sahip@test.local"] {
		t.Fatalf("before the first sign-in: %v", s)
	}
	o.do("POST", "/login", m{"email": "sahip@test.local", "password": pass}, 200, nil)
	if s := seen(); !s["sahip@test.local"] {
		t.Fatalf("after the first sign-in: %v", s)
	}
	var list []station
	if o.do("GET", "/stations", nil, 200, &list); len(list) != 1 || list[0].ID != "benim" {
		t.Fatal(list)
	}
	e.eventually("live state", func() bool { return e.panel.live.Load() != nil })
	for _, r := range []struct {
		method, path string
		want         int
	}{
		{"GET", "/stations/baska", 404}, {"PUT", "/stations/baska", 404}, {"POST", "/stations/baska/password", 404},
		{"GET", "/stations/baska/listeners", 404}, {"DELETE", "/stations/baska/mounts/canli/source", 404}, {"PUT", "/stations/baska/logo", 404},
		{"GET", "/stations/baska/profile", 404}, {"PUT", "/stations/baska/backup-file?name=x", 404},
		{"POST", "/stations", 403}, {"DELETE", "/stations/benim", 403}, {"PUT", "/stations/benim/admin", 403},
		{"GET", "/stations/baska/report/now", 404}, {"GET", "/report/now", 403}, {"GET", "/report", 403}, {"GET", "/stations/benim/report/now", 200},
		{"GET", "/users", 403}, {"GET", "/settings", 403}, {"GET", "/audit", 403}, {"GET", "/blocks", 403}, {"GET", "/system", 403},
		{"GET", "/stations/benim/listeners?ip=1", 403}, {"GET", "/stations/benim/listeners", 200},
	} {
		var body any
		if strings.HasSuffix(r.path, "baska") && r.method == "PUT" {
			body = m{"name": "x"}
		}
		o.do(r.method, r.path, body, r.want, nil)
	}
	o.do("PUT", "/stations/benim", m{"name": "Yeni Ad", "metadata_charset": "windows-1254", "hls_enabled": true, "player_accent": "#112233", "player_background": "#000000"}, 204, nil)
	o.do("PUT", "/stations/benim", m{"name": "Yeni Ad", "metadata_charset": "windows-1254", "player_accent": "red;}"}, 400, nil)
	if b := o.do("GET", "/overview", nil, 200, nil); strings.Contains(b, "memory_bytes") {
		t.Fatal("owner sees server details")
	}

	var key struct{ Key string }
	o.do("POST", "/api-keys", m{"name": "musteri paneli"}, 201, &key)
	k := e.client()
	k.key = key.Key
	k.do("GET", "/stations/benim", nil, 200, nil)
	k.do("GET", "/users", nil, 403, nil)
	for _, r := range [][2]string{{"POST", "/api-keys"}, {"DELETE", "/api-keys/1"}, {"PUT", "/me/password"}, {"POST", "/me/totp"}, {"PUT", "/me/totp"}, {"DELETE", "/me/totp"}, {"POST", "/me/recovery-codes"}} {
		if b := k.do(r[0], r[1], m{}, 403, nil); !strings.Contains(b, "no_key") {
			t.Fatal(r, b)
		}
	}
	a.do("PUT", fmt.Sprintf("/users/%d", made.ID), m{"email": "sahip@test.local", "role": "owner", "password": pass + "2", "stations": []string{"benim"}}, 204, nil)
	k.do("GET", "/me", nil, 401, nil) // a new password also ends the keys of whoever had the old one
	o.do("GET", "/me", nil, 401, nil)
	o.do("POST", "/login", m{"email": "sahip@test.local", "password": pass + "2"}, 200, nil)
	o.do("POST", "/api-keys", m{"name": "musteri paneli"}, 201, &key)
	k.key = key.Key
	k.do("GET", "/me", nil, 200, nil)

	a.do("PUT", fmt.Sprintf("/users/%d", made.ID), m{"email": "sahip@test.local", "role": "owner", "disabled": true, "stations": []string{"benim"}}, 204, nil)
	o.do("GET", "/me", nil, 401, nil)
	k.do("GET", "/me", nil, 401, nil)
}

func TestBackupFileIsConvertedToLiveFormat(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	t.Parallel()
	e := newEnv(t)
	a := e.setup()
	var made struct {
		Password string `json:"source_password"`
	}
	a.do("POST", "/stations", m{"id": "r"}, 201, &made)
	wav := filepath.Join(e.dir, "x.wav")
	if out, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=300:duration=3", wav).CombinedOutput(); err != nil {
		t.Fatal(err, string(out))
	}
	b, _ := os.ReadFile(wav)
	a.do("PUT", "/stations/r/backup-file?name=../../bekleme%20m%C3%BCzi%C4%9Fi.wav", b, 204, nil)
	variant := func(codec string, rate int) func() bool {
		return func() bool {
			var s station
			a.do("GET", "/stations/r", nil, 200, &s)
			for _, v := range s.Backup.Variants {
				if v.Codec == codec && v.SampleRate == rate && v.Status == "ready" && v.Seconds > 2.9 {
					return true
				}
			}
			return false
		}
	}
	e.eventually("default MP3 variant", variant("mp3", 44100))
	// The engine plays the file when no source is connected.
	e.eventually("backup on air", func() bool {
		r, err := http.Get("http://" + e.engine.Addr() + "/r/canli")
		if err != nil {
			return false
		}
		r.Body.Close()
		return r.StatusCode == 200 && r.Header.Get("Content-Type") == "audio/mpeg"
	})
	// An encoder arrives with AAC at 48 kHz.
	enc := exec.Command("ffmpeg", "-loglevel", "error", "-re", "-f", "lavfi", "-i", "sine=sample_rate=48000", "-ac", "2", "-c:a", "aac", "-b:a", "96k", "-f", "adts",
		"-content_type", "audio/aac", "icecast://source:"+made.Password+"@"+e.engine.Addr()+"/r/canli")
	if err := enc.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { enc.Process.Kill(); enc.Wait() }()
	e.eventually("live", func() bool {
		var s station
		a.do("GET", "/stations/r", nil, 200, &s)
		return s.Mounts[0].Live != nil && s.Mounts[0].Live.State == "live" && s.Mounts[0].Live.Codec == "aac"
	})
	if err := e.panel.recordLive(t.Context(), "", e.panel.live.Load()); err != nil {
		t.Fatal(err)
	}
	e.eventually("AAC variant", variant("aac", 48000))

	a.do("PUT", "/stations/r/backup-file?name=bozuk.mp3", []byte("#EXTM3U\nhttp://127.0.0.1/secret\n"), 204, nil)
	e.eventually("error reported", func() bool {
		var s station
		a.do("GET", "/stations/r", nil, 200, &s)
		return len(s.Backup.Variants) > 0 && s.Backup.Variants[0].Status == "error"
	})
	uploads := func() int { f, _ := os.ReadDir(filepath.Join(e.dir, "media", "uploads")); return len(f) }
	if n := uploads(); n != 1 {
		t.Fatal("replaced file kept", n)
	}
	a.do("DELETE", "/stations/r/backup-file", nil, 204, nil)
	if n := uploads(); n != 0 {
		t.Fatal("deleted file kept", n)
	}
	a.do("PUT", "/stations/r/logo", []byte("<svg/>"), 415, nil)
	a.do("PUT", "/stations/r/logo", append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 100)...), 204, nil)
	a.do("PUT", "/stations/r/logo", make([]byte, maxLogo+10), 413, nil)
	e.eventually("logo served", func() bool {
		r, _ := http.Get("http://" + e.engine.Addr() + "/r/logo")
		r.Body.Close()
		return r.StatusCode == 200
	})
}

func TestTrafficQuota(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.setup()
	a.do("POST", "/stations", m{"id": "r", "quotas": m{"max_mounts": 1, "monthly_traffic_gb": 1}}, 201, nil)
	start := time.Now()
	push := func(started time.Time, n int64) {
		if err := e.panel.recordLive(t.Context(), "", &engineStatus{Started: started, Mounts: []engineMount{{Station: "r", Mount: "canli", BytesOut: n}}}); err != nil {
			t.Fatal(err)
		}
	}
	push(start, 300e6)
	push(start, 500e6)
	push(start.Add(time.Hour), 400e6) // the engine restarted and counts from zero
	var s station
	if a.do("GET", "/stations/r", nil, 200, &s); s.TrafficBytes != 900e6 || s.OverQuota {
		t.Fatal(s.TrafficBytes)
	}
	push(start.Add(time.Hour), 600e6)
	snap, err := e.panel.buildSnapshot(t.Context(), e.panel.db)
	if err != nil || !snap.Stations[0].NoNewListeners {
		t.Fatal("quota not enforced", err)
	}
}

func TestSettings(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.setup()
	a.do("PUT", "/settings/retention", m{"value": m{"ip_days": 3}}, 400, nil) // no reason
	a.do("PUT", "/settings/retention", m{"value": m{"ip_days": 3}, "reason": "veri azaltma"}, 204, nil)
	a.do("PUT", "/settings/law5651", m{"value": m{"retention_days": 100}, "reason": "deneme"}, 400, nil)
	a.do("PUT", "/settings/geo", m{"value": m{"account_id": "1", "license_key": "cok-gizli"}}, 204, nil)
	a.do("PUT", "/settings/tls", m{"value": m{"stream_domain": "a b"}}, 400, nil)
	a.do("PUT", "/settings/yok", m{"value": m{}}, 404, nil)
	a.do("PUT", "/settings/home", m{"value": m{"html": strings.Repeat("x", config.MaxHomePage+1)}}, 400, nil)
	a.do("PUT", "/settings/home", m{"value": m{"html": "<h1>Güzel\x00 radyo</h1>"}}, 204, nil)
	if snap, err := e.panel.buildSnapshot(t.Context(), e.panel.db); err != nil || snap.HomePage != "<h1>Güzel radyo</h1>" {
		t.Fatal("home page:", err)
	}
	if strings.Contains(a.do("GET", "/audit", nil, 200, nil), "radyo</h1>") {
		t.Fatal("the activity log holds the whole home page")
	}
	a.do("PUT", "/settings/home", m{"value": m{"html": " \n"}}, 204, nil)
	if snap, _ := e.panel.buildSnapshot(t.Context(), e.panel.db); snap.HomePage != defaultHome || !strings.Contains(snap.HomePage, "rootStation Broadcast Server") {
		t.Fatal("an empty home page must bring back the built-in page")
	}
	b := a.do("GET", "/settings", nil, 200, nil) + a.do("GET", "/audit", nil, 200, nil)
	if strings.Contains(b, "cok-gizli") || !strings.Contains(b, secretMask) || !strings.Contains(b, "veri azaltma") {
		t.Fatal(b)
	}
	a.do("PUT", "/settings/geo", m{"value": m{"account_id": "2", "license_key": secretMask}}, 204, nil)
	set, _ := e.panel.settings(t.Context())
	if k, err := e.panel.box.open(set.Geo.LicenseKey); err != nil || k != "cok-gizli" || set.Retention.IPDays != 3 {
		t.Fatal(k, err)
	}
	// Administrators who save different sections at the same time keep both changes.
	for i := range 5 {
		var wg sync.WaitGroup
		wg.Go(func() { a.do("PUT", "/settings/limits", m{"value": m{"max_listeners": 1000 + i}}, 204, nil) })
		wg.Go(func() {
			a.do("PUT", "/settings/retention", m{"value": m{"session_days": 50 + i}, "reason": "deneme"}, 204, nil)
		})
		wg.Go(func() {
			a.do("PUT", "/settings/general", m{"value": m{"timezone": []string{"UTC", "Europe/Berlin"}[i%2]}}, 204, nil)
		})
		wg.Wait()
		if set, _ := e.panel.settings(t.Context()); set.Limits.MaxListeners != 1000+i || set.Retention.SessionDays != 50+i || set.General.Timezone != []string{"UTC", "Europe/Berlin"}[i%2] {
			t.Fatalf("%+v", set)
		}
	}
	a.do("POST", "/blocks", m{"prefix": "0.0.0.0/0", "reason": "x", "hours": 1}, 400, nil)
	a.do("POST", "/blocks", m{"prefix": "127.0.0.1", "reason": "x", "hours": 1}, 400, nil)
	a.do("POST", "/blocks", m{"prefix": "203.0.113.7", "reason": "saldırı", "hours": 1}, 204, nil)
	e.eventually("block on engine", func() bool {
		b, err := os.ReadFile(filepath.Join(e.dir, "engine", "stations.json"))
		return err == nil && strings.Contains(string(b), "203.0.113.7/32") && strings.Contains(string(b), `"access_log_days": 3`)
	})
}

func TestTOTPVector(t *testing.T) {
	// RFC 6238, appendix B, shortened to six digits.
	secret := b32.EncodeToString([]byte("12345678901234567890"))
	if c, _ := totpCode(secret, 59/30); c != "287082" {
		t.Fatal(c)
	}
	if c, _ := totpCode(secret, 1111111109/30); c != "081804" {
		t.Fatal(c)
	}
}
