package panel

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maxmind/mmdbwriter"
	"github.com/maxmind/mmdbwriter/mmdbtype"

	"rootstation.com/broadcast-server/internal/archive"
	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/geo"
)

// withStats connects the environment to a fresh ClickHouse database.
// Set RSBS_TEST_CH, e.g. http://default:test@ch:8123/
func (e *env) withStats() {
	e.t.Helper()
	base := os.Getenv("RSBS_TEST_CH")
	if base == "" {
		e.t.Skip("RSBS_TEST_CH is not set")
	}
	name := "t_" + randomToken(12)
	root, err := newClickhouse(base + "default")
	if err != nil {
		e.t.Fatal(err)
	}
	ctx := context.Background()
	if err := root.exec(ctx, "CREATE DATABASE "+name, nil); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { root.exec(ctx, "DROP DATABASE "+name, nil) })
	if e.panel.stats, err = newClickhouse(base + name); err != nil {
		e.t.Fatal(err)
	}
	if err := e.panel.stats.migrate(ctx); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) count(sql string) uint64 {
	e.t.Helper()
	r, err := query[struct {
		N uint64 `json:"n"`
	}](e.t.Context(), e.panel.stats, sql, nil)
	if err != nil {
		e.t.Fatal(err)
	}
	return r[0].N
}

func (e *env) drainAll() {
	e.t.Helper()
	time.Sleep(700 * time.Millisecond) // the engine writes its files twice a second
	for _, n := range []string{"stats", "access"} {
		if err := e.panel.drain(e.t.Context(), e.panel.engine, "", n); err != nil {
			e.t.Fatal(err)
		}
	}
}

func TestReportMatchesEngineCounters(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.withStats()
	a := e.setup()
	var made struct {
		Password string `json:"source_password"`
	}
	a.do("POST", "/stations", m{"id": "r", "name": "=Radyo"}, 201, &made)
	src, err := net.Dial("tcp", e.engine.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	e.eventually("source accepted", func() bool {
		req, _ := http.NewRequest("GET", "http://"+e.engine.Addr()+"/r/nowplaying.json", nil)
		r, err := http.DefaultClient.Do(req)
		return err == nil && r.StatusCode == 200
	})
	req, _ := http.NewRequest("PUT", "/r/canli", nil)
	req.SetBasicAuth("source", made.Password)
	fmt.Fprintf(src, "SOURCE /r/canli ICE/1.0\r\nAuthorization: %s\r\nContent-Type: audio/mpeg\r\n\r\n", req.Header.Get("Authorization"))
	go func() {
		for n := uint32(0); ; n++ {
			if _, err := src.Write(audio.SynthFrame(audio.MP3, 128, 1, n)); err != nil {
				return
			}
			if n > 100 {
				time.Sleep(25 * time.Millisecond)
			}
		}
	}()
	url := "http://" + e.engine.Addr() + "/r/canli"
	e.eventually("on air", func() bool { r, err := http.Head(url); return err == nil && r.StatusCode == 200 })
	for range 12 {
		req, _ := http.NewRequest("GET", url, nil)
		req.Header.Set("User-Agent", "VLC/3.0")
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		io.CopyN(io.Discard, r.Body, 30000)
		r.Body.Close()
	}
	e.eventually("all listeners gone", func() bool {
		st, err := e.panel.engine.status(t.Context())
		return err == nil && st.Listeners == 0
	})
	e.drainAll()

	st, err := e.panel.engine.status(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var rep report
	a.do("GET", "/stations/r/report", nil, 200, &rep)
	if rep.Total.Sessions != 12 || rep.Total.Bytes != st.Mounts[0].BytesOut || rep.Total.Bytes == 0 {
		t.Fatalf("report %+v, engine sent %d bytes", rep.Total, st.Mounts[0].BytesOut)
	}
	if p := rep.By["player"]; len(p) != 1 || p[0].Value != "VLC" || p[0].Sessions != 12 {
		t.Fatalf("%+v", rep.By)
	}
	if err := e.panel.stats.exec(t.Context(), `INSERT INTO minutes (at, station, mount, listeners, peak) VALUES (now() - INTERVAL 7 MINUTE, 'r', 'canli', 3, 9), (now() - INTERVAL 7 MINUTE, 'r', 'dj', 1, 2)`, nil); err != nil {
		t.Fatal(err)
	}
	if a.do("GET", "/stations/r/report", nil, 200, &rep); rep.Peak != 11 {
		t.Fatalf("peak %d, want 11", rep.Peak)
	}
	csv := a.do("GET", "/stations/r/report?format=csv", nil, 200, nil)
	if !strings.Contains(csv, "Player,VLC,12,") || !strings.Contains(csv, "GeoLite") || !strings.Contains(csv, "Ülke,") {
		t.Fatal(csv)
	}
	if csv := a.do("GET", "/stations/r/report?format=csv&lang=en", nil, 200, nil); !strings.Contains(csv, "section,value,sessions") || !strings.Contains(csv, "Country,") {
		t.Fatal(csv)
	}
	if _, err := e.panel.db.Exec(t.Context(), `UPDATE stations SET name = 'Radyo 🎵' WHERE id = 'r'`); err != nil { // a character the PDF library does not know
		t.Fatal(err)
	}
	if pdf := a.do("GET", "/stations/r/report?format=pdf", nil, 200, nil); !strings.HasPrefix(pdf, "%PDF-") || len(pdf) < 5000 {
		t.Fatal("no PDF")
	}
	if b := a.do("GET", "/report?lang=en", nil, 200, nil); !strings.Contains(b, "All stations") {
		t.Fatal(b)
	}
	a.do("GET", "/stations/r/timeline", nil, 200, nil)
	a.do("GET", "/stations/r/songs", nil, 200, nil)

	var log accessPage
	a.do("GET", "/access-log", nil, 400, nil)
	a.do("GET", "/access-log?ip=127.0.0.1", nil, 200, &log)
	n := 0
	for _, r := range log.Records {
		if r.Service == "icecast" && r.SrcIP == "127.0.0.1" && r.Status == 200 && r.Sent > 0 {
			n++
		}
	}
	if n != 12 || log.Truncated {
		t.Fatalf("%d access records\n%+v", n, log)
	}
	if b := a.do("GET", "/audit", nil, 200, nil); !strings.Contains(b, "access_log_viewed") {
		t.Fatal("viewing addresses must be recorded")
	}
	a.do("DELETE", "/access-log?ip=127.0.0.0/8", nil, 204, nil)
	if e.count(`SELECT count() AS n FROM access_log`) != 0 {
		t.Fatal("records not deleted")
	}
}

func TestInterruptedTransferDoesNotDuplicate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.withStats()
	e.setup()
	for range 5 { // five access records
		r, err := http.Get("http://" + e.engine.Addr() + "/yok")
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
	}
	time.Sleep(700 * time.Millisecond)
	ctx := t.Context()
	// Do what drain does, but "crash" before the position is saved.
	b, next, err := e.panel.engine.fetchSpool(ctx, "access", events.Cursor{}, events.Cursor{})
	if err != nil || len(b) == 0 {
		t.Fatal(err, len(b))
	}
	if _, err := e.panel.db.Exec(ctx, `INSERT INTO spool_cursors VALUES ('access', '', $1)`, next.String()); err != nil {
		t.Fatal(err)
	}
	if err := e.panel.store(ctx, "access", "access@"+next.String(), b); err != nil {
		t.Fatal(err)
	}
	r, _ := http.Get("http://" + e.engine.Addr() + "/yok") // a sixth record arrives meanwhile
	r.Body.Close()
	e.drainAll()
	if n := e.count(`SELECT count() AS n FROM access_log WHERE url = '/yok'`); n != 6 {
		t.Fatalf("%d records, want 6", n)
	}
}

func TestRetention(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.withStats()
	a := e.setup()
	a.do("POST", "/stations", m{"id": "r"}, 201, nil)
	ctx := t.Context()
	now := time.Date(2026, 6, 15, 12, 0, 0, 0, time.UTC)
	var acc, ses bytes.Buffer
	for _, d := range []time.Duration{time.Hour, 6 * 24 * time.Hour, 7*24*time.Hour + time.Hour, 8 * 24 * time.Hour, 30 * 24 * time.Hour} {
		json.NewEncoder(&acc).Encode(m{"src_ip": "203.0.113.5", "dst_ip": "::", "start": now.Add(-d), "end": now.Add(-d), "service": "icecast"})
	}
	session := func(age time.Duration, country string, n int) {
		for range n {
			json.NewEncoder(&ses).Encode(events.Session{Station: "r", Mount: "canli", Kind: "icecast", Start: now.Add(-age - time.Minute), End: now.Add(-age), Seconds: 60, Bytes: 1000, Country: country, Player: "VLC", Device: "Telefon"})
		}
	}
	const day = 24 * time.Hour
	session(100*day, "TR", 25)
	session(100*day, "DE", 3)
	session(100*day, "FR", 2)
	session(10*day, "TR", 12)
	session(10*day, "DE", 11)
	session(10*day, "US", 1)
	if err := e.panel.stats.insert(ctx, "access_log", "a", acc.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := e.panel.stats.insert(ctx, "sessions", "s", ses.Bytes()); err != nil {
		t.Fatal(err)
	}
	set, _ := e.panel.settings(ctx)
	before, err := e.panel.buildReport(ctx, "r", now.AddDate(0, 0, -200), now, set)
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // a second run changes nothing
		if detail, err := e.panel.enforceRetention(ctx, now); err != nil {
			t.Fatal(detail, err)
		}
	}
	// Sessions that arrive late, e.g. from a server that was unreachable, count, too.
	ses.Reset()
	session(100*day, "TR", 4)
	if err := e.panel.stats.insert(ctx, "sessions", "late", ses.Bytes()); err != nil {
		t.Fatal(err)
	}
	// This time the panel stops half way.
	d := now.Add(-100 * day).Format(time.DateOnly)
	if _, err := e.panel.db.Exec(ctx, `INSERT INTO rollups VALUES ($1, 'yarim')`, d); err != nil {
		t.Fatal(err)
	}
	if err := e.panel.stats.exec(ctx, `INSERT INTO daily VALUES ('`+d+`', 'r', 'total', '', 4, 240, 4000)`, params{"set:insert_deduplication_token": "daily-yarim-total", "set:insert_deduplicate": 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.panel.buildReport(ctx, "r", now.AddDate(0, 0, -200), now, set); err != errNoStats {
		t.Fatal("a report counts the day twice", err)
	}
	if err := e.panel.finishRollups(ctx); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count() AS n FROM access_log`); n != 2 {
		t.Fatalf("%d addresses left, want the 2 younger than 7 days", n)
	}
	if n := e.count(`SELECT count() AS n FROM sessions`); n != 24 {
		t.Fatalf("%d sessions left", n)
	}
	if n := e.count(`SELECT count() AS n FROM daily WHERE dim = 'country' AND value IN ('DE', 'FR')`); n != 0 {
		t.Fatal("small groups kept their name")
	}
	after, err := e.panel.buildReport(ctx, "r", now.AddDate(0, 0, -200), now, set)
	if err != nil {
		t.Fatal(err)
	}
	before.Total.Sessions, before.Total.Seconds, before.Total.Bytes = before.Total.Sessions+4, before.Total.Seconds+4*60, before.Total.Bytes+4000
	if before.Total != after.Total || after.Total.Sessions != 58 || len(after.Days) != 2 {
		t.Fatalf("totals changed: %+v -> %+v", before.Total, after.Total)
	}
	got := map[string]int64{}
	for _, g := range after.By["country"] {
		got[g.Value] = g.Sessions
	}
	if got["TR"] != 41 || got["DE"] != 11 || got["Diğer"] != 6 { // the four late ones join the group of their day
		t.Fatalf("%v", got)
	}
}

// Groups belong to local days, but the detailed records are deleted by days in UTC.
func TestRollupKeepsGroupsAcrossMidnight(t *testing.T) {
	t.Parallel()
	for _, zone := range []string{"Europe/Istanbul", "America/New_York"} {
		e := newEnv(t)
		e.withStats()
		ctx := t.Context()
		loc, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.panel.db.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('general', jsonb_build_object('timezone', $1::text)) ON CONFLICT (key) DO UPDATE SET value = settings.value || excluded.value`, zone); err != nil {
			t.Fatal(err)
		}
		var b bytes.Buffer
		add := func(at time.Time, country string, n int) {
			for range n {
				json.NewEncoder(&b).Encode(events.Session{Station: "r", Mount: "canli", Kind: "icecast", Start: at.Add(-time.Minute), End: at, Seconds: 60, Bytes: 1000, Country: country, Player: "VLC", Device: "Telefon"})
			}
		}
		d := time.Date(2026, 2, 10, 0, 0, 0, 0, time.UTC) // midnight in UTC, within a local day
		add(d.Add(-time.Hour), "DE", 6)
		add(d.Add(time.Hour), "DE", 6)
		add(d.Add(-time.Hour), "FR", 4)
		add(d.Add(time.Hour), "FR", 5)
		// Ten on two local days are two small groups.
		m := time.Date(2026, 2, 20, 0, 0, 0, 0, loc)
		add(m.Add(-time.Hour), "US", 5)
		add(m.Add(time.Hour), "US", 5)
		if err := e.panel.stats.insert(ctx, "sessions", "s", b.Bytes()); err != nil {
			t.Fatal(err)
		}
		if _, err := e.panel.enforceRetention(ctx, d.AddDate(0, 6, 0)); err != nil {
			t.Fatal(err)
		}
		set, _ := e.panel.settings(ctx)
		if set.General.Timezone != zone {
			t.Fatal(set.General.Timezone)
		}
		r, err := e.panel.buildReport(ctx, "r", d.AddDate(0, 0, -5), d.AddDate(0, 0, 20), set)
		if err != nil {
			t.Fatal(err)
		}
		got := map[string]int64{}
		for _, g := range r.By["country"] {
			got[g.Value] = g.Sessions
		}
		if len(got) != 2 || got["DE"] != 12 || got["Diğer"] != 19 || r.Total.Sessions != 31 || e.count(`SELECT count() AS n FROM sessions`) != 0 {
			t.Fatalf("%s: %v, %+v", zone, got, r.Total)
		}
	}
}

func geoDB(t *testing.T, edition string, rec mmdbtype.Map) []byte {
	t.Helper()
	w, err := mmdbwriter.New(mmdbwriter.Options{DatabaseType: edition, IncludeReservedNetworks: true})
	if err != nil {
		t.Fatal(err)
	}
	_, n, _ := net.ParseCIDR("203.0.113.0/24")
	if err := w.Insert(n, rec); err != nil {
		t.Fatal(err)
	}
	var db bytes.Buffer
	w.WriteTo(&db)
	return db.Bytes()
}

func geoArchive(t *testing.T, edition string, rec mmdbtype.Map) []byte {
	db := geoDB(t, edition, rec)
	var out bytes.Buffer
	gz := gzip.NewWriter(&out)
	tw := tar.NewWriter(gz)
	tw.WriteHeader(&tar.Header{Name: edition + "_20261228/" + edition + ".mmdb", Size: int64(len(db)), Mode: 0o644})
	tw.Write(db)
	tw.Close()
	gz.Close()
	return out.Bytes()
}

func TestGeoDatabaseUpdate(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	files := map[string][]byte{
		"GeoLite2-City": geoArchive(t, "GeoLite2-City", mmdbtype.Map{"country": mmdbtype.Map{"iso_code": mmdbtype.String("TR")},
			"city": mmdbtype.Map{"names": mmdbtype.Map{"en": mmdbtype.String("İzmir")}}}),
		"GeoLite2-ASN": geoArchive(t, "GeoLite2-ASN", mmdbtype.Map{"autonomous_system_number": mmdbtype.Uint32(64500), "autonomous_system_organization": mmdbtype.String("Örnek Net")}),
	}
	downloads, damage := 0, false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, p, _ := r.BasicAuth(); u != "42" || p != "anahtar" {
			w.WriteHeader(401)
			return
		}
		b := files[strings.Split(r.URL.Path, "/")[3]]
		w.Header().Set("Last-Modified", time.Now().Add(-time.Hour).UTC().Format(http.TimeFormat))
		if r.URL.Query().Get("suffix") == "tar.gz.sha256" {
			fmt.Fprintf(w, "%x  file.tar.gz\n", sha256.Sum256(b))
			return
		}
		if r.Method == "GET" {
			downloads++
		}
		if damage {
			b = append(bytes.Clone(b), 0)
		}
		w.Write(b)
	}))
	defer srv.Close()
	e.panel.cfg.GeoURL = srv.URL
	a := e.setup()
	a.do("PUT", "/settings/geo", m{"value": m{"account_id": "42", "license_key": "yanlis"}}, 204, nil)
	if err := e.panel.updateGeo(t.Context()); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatal(err)
	}
	a.do("PUT", "/settings/geo", m{"value": m{"account_id": "42", "license_key": "anahtar"}}, 204, nil)
	damage = true
	if err := e.panel.updateGeo(t.Context()); err == nil || !strings.Contains(err.Error(), "damaged") {
		t.Fatal(err)
	}
	damage, downloads = false, 0
	for range 2 {
		if err := e.panel.updateGeo(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if downloads != 2 {
		t.Fatalf("%d downloads, want one per edition", downloads)
	}
	r := geo.Open(e.panel.geoDir())
	defer r.Close()
	if p := r.Lookup(netip.MustParseAddr("203.0.113.9")); p != (geo.Place{Country: "TR", City: "İzmir", ASN: 64500, ASOrg: "Örnek Net"}) {
		t.Fatalf("%+v", p)
	}
	if p := r.Lookup(netip.MustParseAddr("192.0.2.1")); p != (geo.Place{}) {
		t.Fatalf("%+v", p)
	}
	// Without a license the old file may stay at most 30 days.
	a.do("PUT", "/settings/geo", m{"value": m{"account_id": "", "license_key": ""}}, 204, nil)
	old := time.Now().Add(-31 * 24 * time.Hour)
	path := filepath.Join(e.panel.geoDir(), geo.CityFile)
	os.Chtimes(path, old, old)
	if err := e.panel.updateGeo(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err == nil {
		t.Fatal("expired database kept")
	}
}

func TestArchiveAccess(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	svc, err := archive.NewService(archive.Config{Dir: filepath.Join(e.dir, "archive"), Key: bytes.Repeat([]byte{1}, 32), Location: time.UTC,
		Socket: filepath.Join(e.dir, "e.sock"), Token: "gizli"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { svc.Run(ctx); close(done) }()
	srv := httptest.NewServer(svc.Handler())
	t.Cleanup(func() { srv.Close(); cancel(); <-done })
	e.panel.cfg.ArchiveURL, e.panel.cfg.ArchiveToken = srv.URL, "gizli"
	a := e.setup()
	a.do("PUT", "/settings/law5651", m{"value": m{"enabled": true, "retention_days": 400}, "reason": "yer sağlayıcı"}, 204, nil)
	e.panel.syncArchive(ctx)
	e.eventually("engine keeps records", func() bool {
		b, err := os.ReadFile(filepath.Join(e.dir, "engine", "stations.json"))
		return err == nil && strings.Contains(string(b), `"archive_5651": true`)
	})
	for range 3 {
		if r, err := http.Get("http://" + e.engine.Addr() + "/yok"); err == nil {
			r.Body.Close()
		}
	}
	e.eventually("records archived", func() bool {
		var st archive.Status
		a.do("GET", "/archive", nil, 200, &st)
		return st.Enabled && st.OpenRecords >= 3
	})
	e.panel.syncArchive(ctx) // notes the number of records in the file being written
	var res []archive.Result
	if a.do("POST", "/archive/verify", nil, 200, &res); len(res) != 1 || !res[0].Open || res[0].Records < 3 || len(res[0].Problems) > 0 {
		t.Fatalf("an untouched archive: %+v", res)
	}
	q := func(change m) m {
		in := m{"from": time.Now().Add(-time.Hour), "to": time.Now().Add(time.Hour), "ip": "127.0.0.1", "reason": "resmi talep 2026/1", "code": "000000"}
		for k, v := range change {
			in[k] = v
		}
		return in
	}
	if b := a.do("POST", "/archive/export", q(nil), 403, nil); !strings.Contains(b, "totp_needed") {
		t.Fatal(b)
	}
	var sec struct{ Secret string }
	a.do("POST", "/me/totp", nil, 200, &sec)
	step := time.Now().Unix() / totpStep
	code := func(s int64) string { c, _ := totpCode(strings.ToLower(sec.Secret), s); return c }
	a.do("PUT", "/me/totp", m{"code": code(step - 1)}, 200, nil)
	a.do("POST", "/archive/export", q(nil), 403, nil)
	a.do("POST", "/archive/export", q(m{"code": code(step), "reason": ""}), 400, nil)
	zip := a.do("POST", "/archive/export", q(m{"code": code(step)}), 200, nil)
	res, err = archive.VerifyExport(strings.NewReader(zip), int64(len(zip)), nil)
	if err != nil || len(res) != 1 || res[0].Records < 3 {
		t.Fatalf("%+v %v", res, err)
	}
	a.do("POST", "/archive/export", q(m{"code": code(step)}), 403, nil) // a code works once
	var checked []archive.Result
	a.do("POST", "/archive/verify", nil, 200, &checked)
	for _, r := range checked {
		if len(r.Problems) > 0 {
			t.Fatalf("%+v", r)
		}
	}
	// The host of the archive deletes the closed file.
	e.panel.syncArchive(ctx)
	var ast archive.Status
	a.do("GET", "/archive", nil, 200, &ast)
	if len(ast.Files) != 1 {
		t.Fatalf("%+v", ast)
	}
	gone, _ := filepath.Glob(filepath.Join(e.dir, "archive", strings.TrimSuffix(ast.Files[0].File, filepath.Ext(ast.Files[0].File))+"*"))
	if len(gone) == 0 {
		t.Fatal("no files", ast.Files[0].File)
	}
	for _, f := range gone {
		os.Remove(f)
	}
	if b := a.do("POST", "/archive/verify", nil, 200, nil); !strings.Contains(b, "disappeared") {
		t.Fatal(b)
	}
	if b := a.do("GET", "/audit", nil, 200, nil); !strings.Contains(b, "resmi talep 2026/1") || !strings.Contains(b, "archive_verified") {
		t.Fatal(b)
	}
	if b := a.do("GET", "/system", nil, 200, nil); !strings.Contains(b, "no_timestamp_service") {
		t.Fatal(b)
	}
}

func TestWitness(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx, now := t.Context(), time.Now()
	see := func(st archive.Status) {
		if err := e.panel.witnessArchive(ctx, &st); err != nil {
			t.Fatal(err)
		}
	}
	see(archive.Status{OpenFile: "b", OpenRecords: 7, Files: []archive.FileInfo{{File: "a", Manifest: "aa", Records: 5, Closed: now.Add(-24 * time.Hour)}, {File: "old", Manifest: "oo", Records: 1, Closed: now.Add(-366 * 24 * time.Hour)}}})
	see(archive.Status{OpenFile: "b", OpenRecords: 3, Files: []archive.FileInfo{{File: "a", Manifest: "changed", Records: 5, Closed: now}}})
	for _, c := range []struct {
		res  []archive.Result
		want string
	}{
		{[]archive.Result{{File: "a", Manifest: "aa", Records: 5}, {File: "b", Records: 8, Open: true}}, ""},
		{[]archive.Result{{File: "a", Manifest: "aa", Records: 5}, {File: "b", Manifest: "new", Records: 7}}, ""},
		{[]archive.Result{{File: "a", Manifest: "changed", Records: 5}, {File: "b", Records: 8}}, "a: the file and its manifest"},
		{[]archive.Result{{File: "a", Manifest: "aa", Records: 5}, {File: "b", Records: 6}}, "b: the file has 6 records"},
		{[]archive.Result{{File: "a", Manifest: "aa", Records: 5}}, "b: the file has disappeared"},
		{[]archive.Result{{File: "b", Records: 8}}, "a: the file has disappeared"},
	} {
		known, err := e.panel.archiveWitness(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got := compareWitness(known, c.res, now)
		var all []string
		for _, r := range got {
			for _, p := range r.Problems {
				all = append(all, r.File+": "+p)
			}
		}
		if c.want == "" && len(all) > 0 || c.want != "" && (len(all) != 1 || !strings.HasPrefix(all[0], c.want)) {
			t.Fatalf("%q, want %q", all, c.want)
		}
	}
}

func TestBadRecordsDoNotStopTheOthers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.withStats()
	a := e.setup()
	var b bytes.Buffer
	for i, ip := range []string{"203.0.113.1", "fe80::1%eth0", "", "nonsense", "2001:db8::1"} {
		json.NewEncoder(&b).Encode(events.Access{Phase: "close", ID: fmt.Sprint(i), SrcIP: ip, DstIP: ip, Start: time.Now(), End: time.Now()})
	}
	if err := e.panel.store(t.Context(), "access", "t1", b.Bytes()); err != nil {
		t.Fatal(err)
	}
	if n := e.count(`SELECT count() AS n FROM access_log`); n != 5 {
		t.Fatal(n)
	}
	lines := [][]byte{}
	for i := range 9 {
		ip := "203.0.113.9"
		if i == 4 || i == 7 {
			ip = "refused"
		}
		lines = append(lines, []byte(`{"src_ip":"`+ip+`","id":"x"}`+"\n"))
	}
	for range 2 { // the repetition after a crash adds nothing
		if lost, err := e.panel.stats.insertLenient(t.Context(), "access_log", "t2", lines); err != nil || lost != 2 {
			t.Fatal(lost, err)
		}
	}
	if n := e.count(`SELECT count() AS n FROM access_log WHERE id = 'x'`); n != 7 {
		t.Fatal(n)
	}
	if err := e.panel.stats.exec(t.Context(), `INSERT INTO access_log (src_ip, start, end) SELECT '198.51.100.1', now() - 60, now() - 60 FROM numbers(10005)`, nil); err != nil {
		t.Fatal(err)
	}
	var p accessPage
	if a.do("GET", "/access-log?ip=198.51.100.1", nil, 200, &p); len(p.Records) != maxAccessRows || !p.Truncated {
		t.Fatal(len(p.Records), p.Truncated)
	}
}
