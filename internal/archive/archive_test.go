package archive

import (
	"archive/zip"
	"bytes"
	"crypto/x509"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/cluster"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/engine"
	"rootstation.com/broadcast-server/internal/events"
)

var testKey = bytes.Repeat([]byte{7}, 32)

// opensslTSA runs a timestamp service made of OpenSSL, an implementation
// independent from the one that checks the tokens.
type opensslTSA struct {
	*httptest.Server
	down  atomic.Bool
	roots *x509.CertPool
	ca    string
}

func newTSA(t *testing.T) *opensslTSA {
	t.Helper()
	if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl is not installed")
	}
	dir := t.TempDir()
	run := func(args ...string) {
		t.Helper()
		c := exec.Command("openssl", args...)
		c.Dir = dir
		if b, err := c.CombinedOutput(); err != nil {
			t.Fatalf("openssl %v: %v\n%s", args, err, b)
		}
	}
	os.WriteFile(filepath.Join(dir, "tsa.cnf"), []byte(`
[tsa]
default_tsa = t
[t]
serial = serial
signer_cert = tsa.pem
certs = ca.pem
signer_key = tsa.key
signer_digest = sha256
default_policy = 1.2.3.4.1
digests = sha256
accuracy = secs:1
ess_cert_id_alg = sha256
[ext]
extendedKeyUsage = critical,timeStamping
keyUsage = critical,digitalSignature
`), 0o600)
	os.WriteFile(filepath.Join(dir, "serial"), []byte("01\n"), 0o600)
	run("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=Test CA", "-keyout", "ca.key", "-out", "ca.pem", "-days", "30")
	run("req", "-new", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=Test TSA", "-keyout", "tsa.key", "-out", "tsa.csr")
	run("x509", "-req", "-in", "tsa.csr", "-CA", "ca.pem", "-CAkey", "ca.key", "-CAcreateserial", "-extfile", "tsa.cnf", "-extensions", "ext", "-days", "30", "-out", "tsa.pem")
	s := &opensslTSA{roots: x509.NewCertPool(), ca: filepath.Join(dir, "ca.pem")}
	pem, _ := os.ReadFile(s.ca)
	s.roots.AppendCertsFromPEM(pem)
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, _ := r.BasicAuth()
		if s.down.Load() || u != "hesap" || p != "parola" {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		b, _ := io.ReadAll(r.Body)
		q := filepath.Join(dir, "q.tsq")
		os.WriteFile(q, b, 0o600)
		c := exec.Command("openssl", "ts", "-reply", "-config", "tsa.cnf", "-queryfile", q)
		c.Dir = dir
		out, err := c.Output()
		if err != nil {
			t.Error(err)
		}
		w.Header().Set("Content-Type", "application/timestamp-reply")
		w.Write(out)
	}))
	t.Cleanup(s.Close)
	return s
}

var day0 = time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)

func record(n int, ip string, at time.Time) []byte {
	b, _ := json.Marshal(events.Access{ServerID: "s1", ID: fmt.Sprint(n), Phase: "close", Service: "icecast", SrcIP: ip, SrcPort: 40000, DstIP: "192.0.2.1", DstPort: 443,
		Start: at.Add(-time.Minute), End: at, BytesSent: 1000, Method: "GET", URL: "/radyo1/canli", Status: 200})
	return append(b, '\n')
}

// fill writes n records in blocks of 7, each from its own address.
func fill(t *testing.T, s *Store, from, n int, at time.Time) {
	t.Helper()
	for i := 0; i < n; {
		var b []byte
		for ; i < n && (len(b) == 0 || i%7 != 0); i++ {
			b = append(b, record(from+i, fmt.Sprintf("203.0.113.%d", i%250), at.Add(time.Duration(i)*time.Second))...)
		}
		if err := s.Append("", b, events.Cursor{Seg: 1, Off: int64(from + i)}, at); err != nil {
			t.Fatal(err)
		}
	}
}

func closedArchive(t *testing.T, tsa *opensslTSA, days int) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	s, err := OpenStore(dir, testKey, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	for d := range days {
		at := day0.AddDate(0, 0, d)
		fill(t, s, d*1000, 100+d, at)
		if err := s.Close(at.Add(15 * time.Hour)); err != nil {
			t.Fatal(err)
		}
		if tsa == nil {
			continue
		}
		names, _ := s.names()
		n := names[len(names)-1]
		_, raw, _ := s.manifest(n)
		tok, err := requestStamp(t.Context(), tsa.URL, "hesap", "parola", raw)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(s.path(n, stampSuffix), tok, 0o600)
	}
	return s, dir
}

func problems(t *testing.T, dir string, roots *x509.CertPool) (n int, all string) {
	t.Helper()
	res, err := VerifyDir(dir, testKey, roots)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		n += len(r.Problems)
		if r.Unstamped {
			n++
			all += "no timestamp yet\n"
		}
		all += strings.Join(r.Problems, "\n") + "\n"
	}
	return n, all
}

func copyDir(t *testing.T, from string) string {
	t.Helper()
	to := t.TempDir()
	if err := os.CopyFS(to, os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
	return to
}

func TestVerifyFindsEveryChange(t *testing.T) {
	t.Parallel()
	tsa := newTSA(t)
	_, dir := closedArchive(t, tsa, 3)
	res, err := VerifyDir(dir, testKey, tsa.roots)
	if err != nil || len(res) != 3 {
		t.Fatal(res, err)
	}
	for _, r := range res {
		if len(r.Problems) != 0 || !r.Stamp.Trusted || !strings.Contains(r.Stamp.Signer, "Test TSA") {
			t.Fatalf("%+v %+v", r, r.Stamp)
		}
	}
	if res, _ := VerifyDir(dir, testKey, x509.NewCertPool()); res[0].Stamp.Trusted {
		t.Fatal("unknown timestamp service trusted")
	}
	files, _ := filepath.Glob(filepath.Join(dir, "000002_*"))
	if len(files) != 3 {
		t.Fatal(files)
	}
	// Every single bit counts: flip one in each file at several places.
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for _, at := range []int{0, len(b) / 3, len(b) / 2, len(b) - 2} {
			d := copyDir(t, dir)
			c := bytes.Clone(b)
			c[at] ^= 1
			os.WriteFile(filepath.Join(d, filepath.Base(f)), c, 0o600)
			if n, _ := problems(t, d, nil); n == 0 && !strings.HasSuffix(f, stampSuffix) {
				t.Errorf("change at %d of %s not found", at, filepath.Base(f))
			}
		}
	}
	base := strings.TrimSuffix(files[0], filepath.Ext(files[0]))
	for name, change := range map[string]func(d, base string){
		"file removed":     func(d, b string) { os.Remove(b + ".log"); os.Remove(b + ".json"); os.Remove(b + ".tsr") },
		"records removed":  func(d, b string) { os.Remove(b + ".log") },
		"file cut":         func(d, b string) { st, _ := os.Stat(b + ".log"); os.Truncate(b+".log", st.Size()-400) },
		"timestamp gone":   func(d, b string) { os.Remove(b + ".tsr") },
		"other timestamp":  func(d, b string) { os.Rename(filepath.Join(d, "000001_2026-03-01.tsr"), b+".tsr") },
		"other day copied": func(d, b string) { os.Rename(filepath.Join(d, "000001_2026-03-01.log"), b+".log") },
		// Somebody who has the key can write a consistent file, but not its old timestamp.
		"rewritten with the key": func(d, b string) {
			os.Remove(b + ".log")
			os.Remove(b + ".json")
			for _, x := range []string{".log", ".json", ".tsr"} {
				os.Rename(filepath.Join(d, "000003_2026-03-03"+x), filepath.Join(d, "keep"+x))
			}
			s, err := OpenStore(d, testKey, time.UTC)
			if err != nil {
				t.Fatal(err)
			}
			fill(t, s, 1000, 100, day0.AddDate(0, 0, 1)) // one record less
			if err := s.Close(day0.AddDate(0, 0, 1).Add(15 * time.Hour)); err != nil {
				t.Fatal(err)
			}
			for _, x := range []string{".log", ".json", ".tsr"} {
				os.Rename(filepath.Join(d, "keep"+x), filepath.Join(d, "000003_2026-03-03"+x))
			}
		},
	} {
		d := copyDir(t, dir)
		change(d, filepath.Join(d, filepath.Base(base)))
		n, all := problems(t, d, nil)
		if n == 0 {
			t.Errorf("%s: not found", name)
		}
		t.Logf("%s: %s", name, strings.TrimSpace(all))
	}
	// OpenSSL confirms our files without our software.
	out, err := exec.Command("openssl", "ts", "-verify", "-data", base+".json", "-in", base+".tsr", "-token_in", "-CAfile", tsa.ca).CombinedOutput()
	if err != nil || !bytes.Contains(out, []byte("Verification: OK")) {
		t.Fatalf("%v %s", err, out)
	}
}

func TestExportDisclosesOnlyMatches(t *testing.T) {
	t.Parallel()
	tsa := newTSA(t)
	s, dir := closedArchive(t, tsa, 3)
	for _, c := range []struct {
		q    Query
		want int
	}{
		{Query{day0.Add(-time.Hour), day0.AddDate(0, 0, 9), "203.0.113.5"}, 3},
		{Query{day0.Add(-time.Hour), day0.Add(5 * time.Hour), "203.0.113.5"}, 1},
		{Query{day0.Add(-time.Hour), day0.AddDate(0, 0, 9), "203.0.113.0/30"}, 12},
		{Query{day0.Add(-time.Hour), day0.AddDate(0, 0, 9), ""}, 303},
		{Query{day0.AddDate(1, 0, 0), day0.AddDate(1, 0, 9), ""}, 0},
	} {
		var b bytes.Buffer
		n, err := s.Export(&b, c.q, day0)
		if err != nil || n != c.want {
			t.Fatalf("%+v: %d records, want %d (%v)", c.q, n, c.want, err)
		}
		res, err := VerifyExport(bytes.NewReader(b.Bytes()), int64(b.Len()), tsa.roots)
		if err != nil {
			t.Fatal(err)
		}
		total := int64(0)
		for _, r := range res {
			total += r.Records
			if len(r.Problems) > 0 || !r.Stamp.Trusted {
				t.Fatalf("%+v", r)
			}
		}
		if total != int64(c.want) {
			t.Fatal(total)
		}
	}
	var b bytes.Buffer
	s.Export(&b, Query{day0.Add(-time.Hour), day0.AddDate(0, 0, 9), "203.0.113.5"}, day0)
	z, _ := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	// Change one record in the package, consistently in both of its forms.
	var evil bytes.Buffer
	w := zip.NewWriter(&evil)
	for _, f := range z.File {
		rc, _ := f.Open()
		c, _ := io.ReadAll(rc)
		if strings.Contains(string(c), "203.0.113.6") || strings.Contains(string(c), "203.0.113.4") {
			t.Fatal("the package discloses other addresses")
		}
		if f.Name == recordsFile || f.Name == csvFile {
			c = bytes.Replace(c, []byte("203.0.113.5"), []byte("203.0.113.9"), 1)
		}
		o, _ := w.Create(f.Name)
		o.Write(c)
	}
	w.Close()
	res, err := VerifyExport(bytes.NewReader(evil.Bytes()), int64(evil.Len()), nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(fmt.Sprint(res), "record 1 was changed") {
		t.Fatalf("%+v", res)
	}
	raw, _ := os.ReadFile(filepath.Join(dir, "000001_2026-03-01.log"))
	if bytes.Contains(raw, []byte("203.0.113")) {
		t.Fatal("the archive is not encrypted")
	}
}

func TestCrashAnywhereInABlock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := OpenStore(dir, testKey, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	s.Append("", record(1, "192.0.2.1", day0), events.Cursor{Seg: 1, Off: 10}, day0)
	good := s.size
	s.Append("", record(2, "192.0.2.2", day0), events.Cursor{Seg: 1, Off: 20}, day0)
	full, _ := os.ReadFile(s.path(s.name, logSuffix))
	for cut := int64(0); cut < int64(len(full)); cut += 13 {
		d := t.TempDir()
		os.WriteFile(filepath.Join(d, s.name+logSuffix), full[:cut], 0o600)
		r, err := OpenStore(d, testKey, time.UTC)
		if err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
		want := events.Cursor{}
		if cut >= good {
			want = events.Cursor{Seg: 1, Off: 10}
		}
		if r.Cursor("") != want {
			t.Fatalf("cut at %d: position %v, want %v", cut, r.Cursor(""), want)
		}
		if err := r.Append("", record(3, "192.0.2.3", day0), events.Cursor{Seg: 1, Off: 30}, day0); err != nil {
			t.Fatal(err)
		}
		if err := r.Close(day0); err != nil {
			t.Fatalf("cut at %d: %v", cut, err)
		}
		m, _, _ := r.manifest(s.name)
		if wantN := int64(1); m.Records != wantN && !(cut >= good && m.Records == 2) {
			t.Fatalf("cut at %d: %d records", cut, m.Records)
		}
	}
	if _, err := OpenStore(dir, bytes.Repeat([]byte{8}, 32), time.UTC); err == nil {
		t.Fatal("opened with a wrong key")
	}
}

func TestExpire(t *testing.T) {
	t.Parallel()
	s, dir := closedArchive(t, nil, 5)
	year := 365 * 24 * time.Hour
	if d, err := s.Expire(day0.Add(year), year); err != nil || len(d) != 0 {
		t.Fatal(d, err)
	}
	d, err := s.Expire(day0.AddDate(0, 0, 1).Add(16*time.Hour).Add(year), year)
	if err != nil || len(d) != 2 {
		t.Fatal(d, err)
	}
	left, _ := os.ReadDir(dir)
	if len(left) != 6 {
		t.Fatal(left)
	}
	if _, all := problems(t, dir, nil); strings.Contains(all, "missing") {
		t.Fatal(all)
	}
}

func TestTree(t *testing.T) {
	t.Parallel()
	for n := 1; n < 40; n++ {
		var tr tree
		var ps []*proof
		for i := range n {
			p := &proof{}
			ps = append(ps, p)
			tr.add([]byte{byte(i)}, p)
		}
		root := tr.root()
		for i, p := range ps {
			if got, err := p.check([]byte{byte(i)}); err != nil || got != root || p.Index != int64(i) {
				t.Fatal(n, i, err)
			}
			if got, _ := p.check([]byte{byte(i + 1)}); got == root {
				t.Fatal("wrong record accepted")
			}
		}
	}
}

// The whole way: engine, archive service, timestamp outage and export.
func TestServiceWithEngine(t *testing.T) {
	t.Parallel()
	tsa := newTSA(t)
	dir := t.TempDir()
	sock := filepath.Join(dir, "e.sock")
	cfg := &config.Engine{ServerID: "s1", Listen: []string{"127.0.0.1:0"}, InternalSocket: sock, DataDir: filepath.Join(dir, "engine")}
	if err := cfg.SetDefaults("/"); err != nil {
		t.Fatal(err)
	}
	e, err := engine.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	snap := &config.Snapshot{}
	snap.Limits.Archive5651 = true
	if err := e.Apply(snap); err != nil {
		t.Fatal(err)
	}
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	conf := Config{Dir: filepath.Join(dir, "archive"), Key: testKey, Location: time.UTC, Socket: sock, Token: "gizli", Roots: tsa.roots}
	s, err := NewService(conf)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(s.Handler())
	defer api.Close()
	call := func(method, path, token string, in any) (int, []byte) {
		t.Helper()
		b, _ := json.Marshal(in)
		req, _ := http.NewRequest(method, api.URL+path, bytes.NewReader(b))
		req.Header.Set("Authorization", "Bearer "+token)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		out, _ := io.ReadAll(r.Body)
		return r.StatusCode, out
	}
	if c, _ := call("GET", "/status", "yanlis", nil); c != 401 {
		t.Fatal(c)
	}
	set := Settings{Enabled: true, RetentionDays: 365, TSAURL: tsa.URL, TSAUser: "hesap", TSAPassword: "parola"}
	if c, b := call("PUT", "/settings", "gizli", Settings{Enabled: true, RetentionDays: 200}); c != 400 {
		t.Fatal(c, string(b))
	}
	if c, b := call("PUT", "/settings", "gizli", set); c != 200 {
		t.Fatal(c, string(b))
	}
	if b, _ := os.ReadFile(s.settingsPath()); len(b) == 0 || bytes.Contains(b, []byte("parola")) {
		t.Fatal("password stored in the clear")
	}
	get := func(n int) {
		for i := range n {
			r, err := http.Get(fmt.Sprintf("http://%s/radyo%d/canli", e.Addr(), i))
			if err != nil {
				t.Fatal(err)
			}
			r.Body.Close()
		}
	}
	now := time.Now()
	get(20)
	time.Sleep(700 * time.Millisecond)
	s.step(t.Context(), now)
	// The service restarts in the middle of the day.
	if s, err = NewService(conf); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(s.settings(), set) {
		t.Fatal("settings lost")
	}
	get(10)
	time.Sleep(700 * time.Millisecond)
	tsa.down.Store(true)
	s.step(t.Context(), now)
	s.step(t.Context(), now.Add(24*time.Hour)) // the day ends, the timestamp service is down
	st, err := s.Status()
	if err != nil || len(st.Files) != 1 || st.Files[0].Records != 30 || st.Unstamped != 1 || !strings.Contains(fmt.Sprint(st.Warnings), "timestamp_failed") {
		t.Fatalf("%+v %v", st, err)
	}
	tsa.down.Store(false)
	s.step(t.Context(), now.Add(24*time.Hour+30*time.Second)) // too early to ask again
	if st, _ := s.Status(); st.Unstamped != 1 {
		t.Fatal("no pause between attempts")
	}
	s.step(t.Context(), now.Add(24*time.Hour+2*time.Minute))
	if st, _ := s.Status(); st.Unstamped != 0 || len(st.Warnings) != 0 {
		t.Fatalf("%+v", st)
	}
	// Records of today are closed and stamped for the export.
	get(5)
	time.Sleep(700 * time.Millisecond)
	api2 := httptest.NewServer(s.Handler())
	defer api2.Close()
	api.URL = api2.URL
	c, b := call("POST", "/export", "gizli", Query{now.Add(-time.Minute), time.Now().Add(time.Minute), "127.0.0.1"})
	if c != 200 {
		t.Fatal(c, string(b))
	}
	res, err := VerifyExport(bytes.NewReader(b), int64(len(b)), tsa.roots)
	if err != nil || len(res) != 2 || res[0].Records+res[1].Records != 35 || len(res[0].Problems)+len(res[1].Problems) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
	if c, b := call("POST", "/verify", "gizli", nil); c != 200 || strings.Contains(string(b), "problems") {
		t.Fatal(c, string(b))
	}
	if left, _ := filepath.Glob(filepath.Join(conf.Dir, "*.tmp")); len(left) != 0 {
		t.Fatal(left)
	}
}

func TestClockOffset(t *testing.T) {
	t.Parallel()
	c, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	go func() {
		b := make([]byte, 100)
		for {
			_, from, err := c.ReadFrom(b)
			if errors.Is(err, net.ErrClosed) {
				return
			}
			a := make([]byte, 48)
			a[0], a[1] = 4<<3|4, 2
			copy(a[24:], b[40:48])
			at := ntpTime(time.Now().Add(-3 * time.Second))
			binary.BigEndian.PutUint64(a[32:], at)
			binary.BigEndian.PutUint64(a[40:], at)
			c.WriteTo(a, from)
		}
	}()
	off, err := ntpOffset(c.LocalAddr().String())
	if err != nil || off < 2900*time.Millisecond || off > 3100*time.Millisecond {
		t.Fatal(off, err)
	}
}

// Records of an edge server reach the same archive, read with the weak token.
func TestArchiveReadsEdges(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	start := func(id string, edge bool) *engine.Engine {
		cfg := &config.Engine{ServerID: id, Edge: edge, Listen: []string{"127.0.0.1:0"}, ClusterListen: []string{"127.0.0.1:0"}, InternalSocket: filepath.Join(dir, id+".sock"), DataDir: filepath.Join(dir, id)}
		if err := cfg.SetDefaults("/"); err != nil {
			t.Fatal(err)
		}
		e, err := engine.New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		snap := &config.Snapshot{}
		snap.Limits.Archive5651 = true
		if err := e.Apply(snap); err != nil {
			t.Fatal(err)
		}
		if err := e.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(e.Close)
		return e
	}
	mainEngine, edge := start("ana", false), start("kenar1", true)
	id, err := cluster.LoadIdentity(filepath.Join(dir, "kenar1", "cluster.pem"))
	if err != nil {
		t.Fatal(err)
	}
	control, err := cluster.LoadToken(filepath.Join(dir, "kenar1", "cluster.token"))
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewService(Config{Dir: filepath.Join(dir, "archive"), Key: testKey, Location: time.UTC, Socket: filepath.Join(dir, "ana.sock"), Token: "x"})
	if err != nil {
		t.Fatal(err)
	}
	good := cluster.Peer{Address: edge.ClusterAddr(), Fingerprint: id.Fingerprint, Token: cluster.ArchiveToken(control)}
	dead := cluster.Peer{Address: "127.0.0.1:1", Fingerprint: id.Fingerprint, Token: good.Token}
	if err := s.Apply(Settings{Enabled: true, RetentionDays: 365, Edges: []Edge{{"kenar1", good}, {"kenar2", dead}}}); err != nil {
		t.Fatal(err)
	}
	for _, e := range []*engine.Engine{mainEngine, edge, edge} {
		r, err := http.Get("http://" + e.Addr() + "/yok")
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
	}
	time.Sleep(700 * time.Millisecond)
	for range 3 { // repeated reading must not repeat records
		s.step(t.Context(), time.Now())
	}
	var zip bytes.Buffer
	n, err := s.Export(t.Context(), &zip, Query{From: time.Now().Add(-time.Hour), To: time.Now().Add(time.Hour)})
	if err != nil || n != 3 {
		t.Fatal(n, err)
	}
	s.mu.Lock()
	s.silent["kenar2"] = time.Now().Add(-time.Hour)
	s.mu.Unlock()
	st, err := s.Status()
	if err != nil || !slices.Contains(st.Warnings, "edge_unreachable") {
		t.Fatal(err, st.Warnings)
	}
}
