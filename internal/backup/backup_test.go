package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestSchedule(t *testing.T) {
	loc, _ := time.LoadLocation("Europe/Istanbul")
	at := func(s string) time.Time { v, _ := time.ParseInLocation("2006-01-02 15:04", s, loc); return v }
	day, week := Defaults(), Defaults()
	day.Enabled, week.Enabled, week.Weekly, week.Weekday = true, true, true, 0 // Sunday, 04:00
	for _, c := range []struct {
		s               *Settings
		now, last, next string
	}{
		{&day, "2026-12-29 03:59", "2026-12-28 04:00", "2026-12-29 04:00"},
		{&day, "2026-12-29 04:00", "2026-12-29 04:00", "2026-12-30 04:00"},
		{&day, "2026-12-31 23:00", "2026-12-31 04:00", "2027-01-01 04:00"},
		{&week, "2026-12-29 12:00", "2026-12-27 04:00", "2027-01-03 04:00"},
	} {
		if l, n := c.s.last(at(c.now), loc), c.s.Next(at(c.now), loc); !l.Equal(at(c.last)) || !n.Equal(at(c.next)) {
			t.Errorf("%s: %v, %v", c.now, l, n)
		}
	}
	berlin, _ := time.LoadLocation("Europe/Berlin")
	night := Defaults()
	night.Time = "02:30" // does not exist on 2026-03-29
	if n := night.Next(time.Date(2026, 3, 28, 12, 0, 0, 0, berlin), berlin); n.Day() != 29 {
		t.Error(n)
	}

	now := at("2026-12-29 10:00")
	r := func(when, state string, scheduled bool) row {
		return row{Created: at(when), State: state, Scheduled: scheduled}
	}
	for name, c := range map[string]struct {
		list []row
		want bool
	}{
		"never":              {nil, true},
		"yesterday":          {[]row{r("2026-12-28 04:00", "ready", true)}, true},
		"today":              {[]row{r("2026-12-29 04:00", "ready", true)}, false},
		"by hand":            {[]row{r("2026-12-29 09:00", "ready", false)}, true},
		"just failed":        {[]row{r("2026-12-29 09:50", "failed", true)}, false},
		"failed before":      {[]row{r("2026-12-29 04:00", "failed", true)}, true},
		"failed three times": {[]row{r("2026-12-29 05:10", "failed", true), r("2026-12-29 04:35", "failed", true), r("2026-12-29 04:00", "failed", true)}, false},
		"running":            {[]row{r("2026-12-29 09:59", "running", true)}, false},
	} {
		if got := due(&day, loc, c.list, now); got != c.want {
			t.Errorf("%s: %v", name, got)
		}
	}
	if off := Defaults(); due(&off, loc, nil, now) {
		t.Error("switched off")
	}
}

// fixture has data of all kinds and stand-ins for the two databases.
func fixture(t *testing.T) *Sources {
	if runtime.GOOS == "windows" {
		t.Skip("needs a shell")
	}
	root, bin := t.TempDir(), t.TempDir()
	for name, text := range map[string]string{
		"engine/hls.key": "schluessel", "engine/certs/a.key": "tls", "engine/spool/access/1": "203.0.113.7", "engine/known.json": "{}",
		"panel/secret.key": strings.Repeat("k", 32), "media/uploads/u1": strings.Repeat("müzik", 100000), "media/fallback/logos/a.img": "png", "archive/000001_2026-01-01.log": "x",
	} {
		os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o750)
		os.WriteFile(filepath.Join(root, name), []byte(text), 0o600)
	}
	cfg := filepath.Join(t.TempDir(), "engine.json")
	os.WriteFile(cfg, []byte("{}"), 0o600)
	os.WriteFile(filepath.Join(bin, "pg_dump"), []byte("#!/bin/sh\n[ \"$PGPASSWORD\" = geheim ] || { echo wrong password for $PGUSER >&2; exit 1; }\necho \"-- data of $PGDATABASE\n-- PostgreSQL database dump complete\" >\"$2\"\n"), 0o700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	ch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.Header.Get("X-ClickHouse-Key") != "ck" {
			http.Error(w, "no", http.StatusForbidden)
		} else if strings.HasPrefix(string(b), "SELECT name") {
			io.WriteString(w, "sessions\nsongs\n")
		} else {
			fmt.Fprintf(w, "<%s>", b)
		}
	}))
	t.Cleanup(ch.Close)
	return &Sources{DatabaseURL: "postgres://u:geheim@db/rs", ClickHouseURL: strings.Replace(ch.URL, "://", "://c:ck@", 1) + "/rs", Root: root, Engine: "engine", Files: []string{"panel", "media"},
		Archive: "archive", WorkFactor: 10, Configs: []string{cfg, "/missing"}, Env: map[string]string{"POSTGRES_PASSWORD": "geheim", "ACME_EMAIL": "a b@c", "PATH": "/x"}}
}

func contents(t *testing.T, r io.Reader) map[string]string {
	t.Helper()
	out := map[string]string{}
	for tr := tar.NewReader(r); ; {
		h, err := tr.Next()
		if err == io.EOF {
			return out
		}
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out[h.Name] = string(b)
	}
}

func TestCreateAndRead(t *testing.T) {
	s, dir := fixture(t), t.TempDir()
	const name, pass = "rootstation-20261229-040000", "eine lange Parole"
	var steps []string
	locked := false
	size, err := s.create(t.Context(), dir, name, pass, func(v string) { steps = append(steps, v) }, func(f func() error) error { locked = true; return f() })
	if err != nil {
		t.Fatal(err)
	}
	file, _ := os.ReadFile(filepath.Join(dir, name+Suffix))
	if int64(len(file)) != size || !locked || !slices.Equal(steps, []string{"databases", "files", "packing", "checking"}) {
		t.Fatal(size, len(file), steps)
	}
	if left, _ := os.ReadDir(dir); len(left) != 1 {
		t.Error("something was left behind", left)
	}
	if bytes.Contains(file, []byte("geheim")) || bytes.Contains(file, []byte("postgres.sql")) {
		t.Error("not encrypted")
	}
	if err := Decrypt(io.Discard, bytes.NewReader(file), "falsche Parole"); err == nil || !strings.Contains(err.Error(), "wrong passphrase") {
		t.Error(err)
	}
	cut := filepath.Join(dir, "cut")
	os.WriteFile(cut, file[:len(file)-50], 0o600)
	if check(t.Context(), cut, pass) == nil {
		t.Error("a cut file passed the check")
	}
	var plain bytes.Buffer
	if err := Decrypt(&plain, bytes.NewReader(file), pass); err != nil {
		t.Fatal(err)
	}
	z, err := gzip.NewReader(&plain)
	if err != nil {
		t.Fatal(err)
	}
	all := contents(t, z)
	get := func(n string) string { return all[name+"/"+n] }
	if get("env") != "# From a backup of rootStation Broadcast Server. Contains passwords.\nACME_EMAIL='a b@c'\nPOSTGRES_PASSWORD=geheim\n" {
		t.Error(get("env"))
	}
	if get("clickhouse/songs.native") != "<SELECT * FROM songs FORMAT Native>" || get("engine.json") != "{}" || !strings.Contains(get("postgres.sql"), "data of rs") {
		t.Error("databases or settings are missing")
	}
	engine, files, archive := contents(t, strings.NewReader(get("engine.tar"))), contents(t, strings.NewReader(get("files.tar"))), contents(t, strings.NewReader(get("archive.tar")))
	if engine["engine/certs/a.key"] != "tls" || files["media/uploads/u1"] != strings.Repeat("müzik", 100000) || archive["archive/000001_2026-01-01.log"] != "x" {
		t.Error("files are missing")
	}
	for n := range engine {
		if strings.Contains(n, "spool") || strings.Contains(n, "known") {
			t.Error("addresses are in the backup:", n)
		}
	}

	s.DatabaseURL = "postgres://u:falsch@db/rs"
	if _, err := s.create(t.Context(), dir, name+"x", pass, func(string) {}, func(f func() error) error { return f() }); err == nil || !strings.Contains(err.Error(), "wrong password") {
		t.Error(err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*x*")); len(left) != 0 {
		t.Error("a failed backup left", left)
	}
}

func TestKey(t *testing.T) {
	file := filepath.Join(t.TempDir(), "key")
	k, err := openKey(file)
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := Seal(k.Recipient().String(), "gizli")
	if err != nil {
		t.Fatal(err)
	}
	k, err = openKey(file)
	s := &Service{key: k}
	if v, err2 := s.open(sealed); err != nil || err2 != nil || v != "gizli" {
		t.Fatal(v, err, err2)
	}
	s.key, _ = openKey(filepath.Join(t.TempDir(), "other"))
	if _, err := s.open(sealed); err == nil {
		t.Fatal("opened with another key")
	}
}

func TestUpload(t *testing.T) {
	var mu sync.Mutex
	objects, parts := map[string][]byte{}, map[string][]byte{}
	broken := 1
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		q := r.URL.Query()
		switch {
		case !strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=ak/"):
			w.WriteHeader(403)
			io.WriteString(w, "<Error><Code>AccessDenied</Code><Message>no</Message></Error>")
		case r.Method == "POST" && q.Has("uploads"):
			io.WriteString(w, "<InitiateMultipartUploadResult><UploadId>u1</UploadId></InitiateMultipartUploadResult>")
		case r.Method == "PUT" && q.Has("partNumber"):
			if broken--; broken == 0 {
				w.WriteHeader(500)
				return
			}
			parts[q.Get("partNumber")] = b
			w.Header().Set("ETag", `"e`+q.Get("partNumber")+`"`)
		case r.Method == "POST":
			var in struct {
				Part []struct {
					PartNumber string
					ETag       string
				}
			}
			xml.Unmarshal(b, &in)
			for _, p := range in.Part {
				objects[r.URL.Path] = append(objects[r.URL.Path], parts[p.PartNumber]...)
			}
		case r.Method == "PUT":
			objects[r.URL.Path] = b
		case r.Method == "DELETE":
			delete(objects, r.URL.Path)
		}
	}))
	defer srv.Close()
	b := newBucket(Remote{Endpoint: srv.URL, Bucket: "yedek", Folder: "radyo/a", Region: "eu", AccessKey: "ak"}, "sk")
	b.part = 1000
	file := filepath.Join(t.TempDir(), "f")
	data := bytes.Repeat([]byte("0123456789"), 350)
	os.WriteFile(file, data, 0o600)
	if err := b.upload(t.Context(), "x.age", file); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(objects["/yedek/radyo/a/x.age"], data) || len(parts) != 4 {
		t.Fatal(len(parts), len(objects["/yedek/radyo/a/x.age"]))
	}
	if err := b.delete(t.Context(), "x.age"); err != nil || len(objects) != 0 {
		t.Fatal(err)
	}
	b.AccessKey = "other"
	if err := b.delete(t.Context(), "x.age"); err == nil || !strings.Contains(err.Error(), "AccessDenied") {
		t.Fatal(err)
	}
}

func TestSettingsValidation(t *testing.T) {
	ok := Defaults()
	ok.Passphrase = "sealed"
	ok.Remote = Remote{Enabled: true, Endpoint: "https://s3.example.com/", Region: "eu-central-1", Bucket: "yedek", Folder: "/a/b/", AccessKey: "a", SecretKey: "s", Keep: 3}
	if err := ok.Validate(); err != nil || ok.Remote.Folder != "a/b" || ok.Remote.Endpoint != "https://s3.example.com" {
		t.Fatal(err, ok.Remote)
	}
	for i, change := range []func(*Settings){
		func(s *Settings) { s.Time = "25:00" }, func(s *Settings) { s.Keep = 0 }, func(s *Settings) { s.Passphrase = "" }, func(s *Settings) { s.Weekday = 7 },
		func(s *Settings) { s.Remote.Endpoint = "file:///etc" }, func(s *Settings) { s.Remote.Endpoint = "https://a/b?c" }, func(s *Settings) { s.Remote.Bucket = "A b" },
		func(s *Settings) { s.Remote.Folder = "../x" }, func(s *Settings) { s.Remote.SecretKey = "" }, func(s *Settings) { s.Remote.Region = "a/b" },
	} {
		s := ok
		if change(&s); s.Validate() == nil {
			t.Error("accepted", i)
		}
	}
}

// Whatever .env can contain for the services must survive a restore.
func TestEnvNamesAreComplete(t *testing.T) {
	b, err := os.ReadFile("../../docker-compose.yml")
	if err != nil {
		t.Skip(err)
	}
	for part := range strings.SplitSeq(string(b), "${") {
		if i := strings.IndexAny(part, ":}"); i > 0 && strings.ToUpper(part[:i]) == part[:i] && !strings.Contains(part[:i], " ") && !slices.Contains(EnvNames, part[:i]) {
			t.Error("missing:", part[:i])
		}
	}
}
