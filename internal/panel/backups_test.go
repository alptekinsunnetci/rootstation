package panel

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/backup"
)

func TestSystemBackups(t *testing.T) {
	e := newEnv(t)
	a := e.setup()
	const pw = "cok-uzun-parola"
	type list struct {
		Backups []systemBackup `json:"backups"`
		Ready   bool           `json:"ready"`
		Online  bool           `json:"service_online"`
		Next    *time.Time     `json:"next_at"`
	}
	var l list
	a.do("GET", "/backups", nil, 200, &l)
	if l.Ready || l.Online || l.Next != nil {
		t.Fatalf("%+v", l)
	}
	a.do("POST", "/backups", nil, 409, nil)
	value := m{"enabled": true, "time": "03:15", "keep": 2, "passphrase": "kurtarma parolasi"}
	a.do("PUT", "/settings/backup", m{"value": value, "password": pass}, 409, nil) // the service has never run

	// The service itself, with a stand-in for pg_dump.
	bin, dir := t.TempDir(), t.TempDir()
	os.WriteFile(filepath.Join(bin, "pg_dump"), []byte("#!/bin/sh\necho \"-- PostgreSQL database dump complete\" >\"$2\"\n"), 0o700)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	e.panel.cfg.BackupDir = dir
	start := func() (stop func()) {
		ctx, cancel := context.WithCancel(t.Context())
		done := make(chan error)
		go func() {
			done <- backup.Run(ctx, backup.Config{Dir: dir, KeyFile: filepath.Join(e.dir, "backup.key"), Poll: 100 * time.Millisecond, Sources: backup.Sources{DatabaseURL: e.panel.cfg.DatabaseURL, Root: e.dir, Engine: "engine", Files: []string{"panel", "media"},
				Archive: "none", WorkFactor: 10, Env: map[string]string{"SERVER_ID": "srv1"}}})
		}()
		return func() { cancel(); <-done }
	}
	stop := start()
	defer func() { stop() }()
	e.eventually("service online", func() bool { a.do("GET", "/backups", nil, 200, &l); return l.Online })
	a.do("PUT", "/settings/backup", m{"value": value}, 403, nil) // without the password
	a.do("PUT", "/settings/backup", m{"value": m{"passphrase": "kisa"}, "password": pass}, 400, nil)
	a.do("PUT", "/settings/backup", m{"value": value, "password": pass}, 204, nil)
	if s := a.do("GET", "/settings", nil, 200, nil); strings.Contains(s, "kurtarma") || !strings.Contains(s, `"passphrase":"`+secretMask) {
		t.Fatal(s)
	}
	a.do("PUT", "/settings/backup", m{"value": m{"passphrase": secretMask, "keep": 1}}, 403, nil) // would delete backups
	a.do("PUT", "/settings/backup", m{"value": m{"passphrase": secretMask, "keep": 1}, "password": pass}, 204, nil)
	a.do("PUT", "/settings/geo", m{"value": m{"account_id": "7"}}, 204, nil) // must not touch other secrets
	set, err := e.panel.settings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if p, err := e.panel.box.open(set.Backup.Passphrase); err == nil || set.Backup.Keep != 1 {
		t.Fatal("the panel can read the passphrase", p)
	}
	if s := a.do("GET", "/audit", nil, 200, nil); strings.Contains(s, "kurtarma") || strings.Contains(s, set.Backup.Passphrase) {
		t.Fatal("the passphrase is in the activity log")
	}

	ready := func(n int) func() bool {
		return func() bool {
			l = list{}
			a.do("GET", "/backups", nil, 200, &l)
			return len(l.Backups) == n && l.Backups[0].State == "ready"
		}
	}
	e.eventually("the missed backup is made at once", ready(1)) // the schedule was switched on after 03:15 or before; both have a missed time
	if !l.Online || l.Next == nil || !l.Backups[0].Scheduled || l.Backups[0].Size == 0 {
		t.Fatalf("%+v", l)
	}
	first := l.Backups[0]

	var out struct{ Ticket string }
	path := "/backups/" + fmt.Sprint(first.ID)
	a.do("POST", path+"/download", m{"password": "falsch"}, 403, nil)
	a.do("POST", path+"/download", m{"password": pass}, 200, &out)
	r, err := a.http.Do(a.request("GET", "/backups/download/"+out.Ticket, nil))
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	r.Body.Close()
	var plain strings.Builder
	if err := backup.Decrypt(&plain, strings.NewReader(string(b)), "kurtarma parolasi"); r.StatusCode != http.StatusOK || err != nil || int64(len(b)) != first.Size {
		t.Fatal(r.Status, err, len(b), first.Size)
	}
	a.do("GET", "/backups/download/"+strings.Repeat("a", 32), nil, 404, nil)

	a.do("POST", "/users", m{"email": "sahip@example.com", "name": "S", "role": "owner", "password": pw}, 201, nil)
	o := e.client()
	o.do("POST", "/login", m{"email": "sahip@example.com", "password": pw}, 200, nil)
	o.do("GET", "/backups", nil, 403, nil)
	o.do("GET", "/backups/download/"+out.Ticket, nil, 403, nil)

	time.Sleep(time.Until(first.Created.Add(1100 * time.Millisecond))) // names count seconds
	a.do("POST", "/backups", nil, 204, nil)
	e.eventually("a second one by hand", ready(2))
	second := l.Backups[0]
	time.Sleep(time.Until(second.Created.Add(1100 * time.Millisecond)))
	a.do("POST", "/backups", nil, 204, nil)
	e.eventually("a third one replaces the second, not the scheduled one", func() bool {
		return ready(2)() && l.Backups[0].ID != second.ID && l.Backups[1].ID == first.ID
	})

	// A file that the database does not know, for example after an interruption, is listed again.
	stop()
	if _, err := e.panel.db.Exec(t.Context(), `UPDATE system_backups SET state = 'failed', stored = false WHERE id = $1`, first.ID); err != nil {
		t.Fatal(err)
	}
	stop = start()
	both := func() bool {
		return ready(2)() && l.Backups[1].State == "ready" && l.Backups[0].Stored && l.Backups[1].Stored
	}
	e.eventually("found again", both)
	for range 10 { // and does not come and go
		if time.Sleep(60 * time.Millisecond); !both() {
			t.Fatalf("%+v", l.Backups)
		}
	}
	a.do("DELETE", "/backups/"+fmt.Sprint(l.Backups[0].ID), m{"password": pass}, 204, nil)
	e.eventually("one left", ready(1))
	path = "/backups/" + fmt.Sprint(l.Backups[0].ID)
	a.do("DELETE", path, m{"password": "falsch"}, 403, nil)
	a.do("DELETE", path, m{"password": pass}, 204, nil)
	e.eventually("deleted", func() bool { files, _ := os.ReadDir(dir); return len(files) == 0 })
	time.Sleep(500 * time.Millisecond)
	if a.do("GET", "/backups", nil, 200, &l); len(l.Backups) != 0 {
		t.Fatal("the schedule made a deleted backup again")
	}
}

func TestStationPage(t *testing.T) {
	e := newEnv(t)
	a := e.setup()
	a.do("POST", "/stations", m{"id": "radyo1", "name": "Radyo Bir"}, 201, nil)
	a.do("PUT", "/stations/radyo1/page", m{"enabled": true, "links": []m{{"label": "x", "url": "javascript:alert(1)"}}}, 400, nil)
	a.do("PUT", "/stations/radyo1/page", m{"enabled": true, "about": " Merhaba ", "links": []m{{"label": "Web", "url": "https://a.example"}}}, 204, nil)
	var s station
	a.do("GET", "/stations/radyo1", nil, 200, &s)
	if !s.Page.Enabled || s.Page.About != "Merhaba" || len(s.Page.Links) != 1 {
		t.Fatalf("%+v", s.Page)
	}
	page := func() (int, string) {
		req, _ := http.NewRequest("GET", "http://"+e.engine.Addr()+"/radyo1", nil)
		req.Header.Set("Accept", "text/html")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0, ""
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	e.eventually("page online", func() bool { c, b := page(); return c == 200 && strings.Contains(b, "Merhaba") })
	covers := func() bool { _, b := page(); return strings.Contains(b, "data-turn") }
	if !covers() {
		t.Error("covers are on by default")
	}
	a.do("PUT", "/stations/radyo1/page", m{"enabled": true, "no_covers": true}, 204, nil)
	e.eventually("covers off", func() bool { return !covers() })
	if a.do("GET", "/stations/radyo1", nil, 200, &s); !s.Page.NoCovers {
		t.Errorf("%+v", s.Page)
	}
	a.do("PUT", "/stations/radyo1/page", m{"enabled": false}, 204, nil)
	e.eventually("page gone", func() bool { c, _ := page(); return c == 404 })
}

// An encoder that keeps changing its format must not fill the disk.
func TestUnusedVariantsAreDropped(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.setup()
	a.do("POST", "/stations", m{"id": "radyo1"}, 201, nil)
	ctx := t.Context()
	for _, q := range []string{
		`INSERT INTO backup_files (station_id, path, name, size) VALUES ('radyo1', 'u', 'u.wav', 1)`,
		`INSERT INTO backup_variants (station_id, codec, sample_rate, channels, bitrate_kbps, path, status, updated_at)
			SELECT 'radyo1', 'opus', 8000 + n, 2, 64, 'v' || n, 'ready', now() - n * interval '1 minute' FROM generate_series(1, 9) n`,
		`UPDATE mounts SET codec = 'opus', sample_rate = 8009, channels = 2, bitrate_kbps = 64, use_fallback_file = true`,
	} {
		if _, err := e.panel.db.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	list, err := loadStations(ctx, e.panel.db, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := e.panel.dropVariants(ctx, list[0]); err != nil {
		t.Fatal(err)
	}
	var left string
	if err := e.panel.db.QueryRow(ctx, `SELECT string_agg(path, ' ' ORDER BY path) FROM backup_variants`).Scan(&left); err != nil || left != "v1 v2 v9" {
		t.Fatal(left, err)
	}
}
