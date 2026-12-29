package video

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/engine"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/videolink"
)

const testKey = "cok-gizli-anahtar"

var testHash = sync.OnceValue(func() string { h, _ := auth.HashPassword(testKey); return h })

type rig struct {
	t      *testing.T
	s      *Service
	e      *engine.Engine
	run    string
	client *http.Client
	base   string
	dir    string
}

func snapshot(change func(*config.Snapshot)) *config.Snapshot {
	s := &config.Snapshot{Stations: []config.Station{
		{ID: "tv1", Kind: config.KindVideo, Name: "Televizyon Bir", SourcePasswordHash: testHash(), MaxBitrateKbps: 6000,
			Page: config.Page{Enabled: true, About: "Hakkında <b>metin</b>"}, Video: &config.Video{LowLatency: true}},
		{ID: "radyo1", Name: "Radyo", Mounts: []config.Mount{{Name: "canli"}}},
	}}
	if change != nil {
		change(s)
	}
	return s
}

func certificate(t *testing.T, dir string) (cert, key string) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "localhost"}, DNSNames: []string{"localhost"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalECPrivateKey(k)
	cert, key = filepath.Join(dir, "c.pem"), filepath.Join(dir, "k.pem")
	os.WriteFile(cert, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600)
	os.WriteFile(key, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb}), 0o600)
	return
}

// start runs an engine and a video service, connected as in an installation.
func start(t *testing.T, snap *config.Snapshot, tweak func(*Config)) *rig {
	t.Helper()
	dir := t.TempDir()
	run, err := os.MkdirTemp("", "rv") // paths of sockets must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	cfg := Config{ServerID: "srv1", DataDir: filepath.Join(dir, "video"), RunDir: run, FilesDir: dir, GeoDir: dir}
	if tweak != nil {
		tweak(&cfg)
	}
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.Start(); err != nil {
		t.Fatal(err)
	}
	ec := &config.Engine{Listen: []string{"127.0.0.1:0"}, Internal: "127.0.0.1:0", DataDir: filepath.Join(dir, "engine"), VideoDir: run, RTMPListen: []string{"127.0.0.1:0"}, SRTListen: []string{"127.0.0.1:0"}, ClusterListen: []string{"127.0.0.1:0"}}
	ec.TLS.Listen = []string{"127.0.0.1:0"}
	ec.TLS.CertFile, ec.TLS.KeyFile = certificate(t, dir)
	if err := ec.SetDefaults("."); err != nil {
		t.Fatal(err)
	}
	e, err := engine.New(ec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, s: s, e: e, run: run, dir: dir, client: &http.Client{Timeout: 15 * time.Second}, base: "http://" + e.Addr()}
	r.apply(snap)
	return r
}

func (r *rig) apply(snap *config.Snapshot) {
	r.t.Helper()
	b, err := json.Marshal(snap)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.s.ApplyJSON(b); err != nil {
		r.t.Fatal(err)
	}
	if err := r.e.ApplyJSON(b); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) get(path string) (int, string) {
	r.t.Helper()
	a, err := r.client.Get(r.base + path)
	if err != nil {
		r.t.Fatal(err)
	}
	defer a.Body.Close()
	b, err := io.ReadAll(a.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	return a.StatusCode, string(b)
}

func (r *rig) wait(what string, f func() bool) {
	r.t.Helper()
	for end := time.Now().Add(20 * time.Second); !f(); time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			r.t.Fatal("timeout:", what)
		}
	}
}

type encoder struct {
	cmd *exec.Cmd
	out bytes.Buffer
	end chan error
}

// encode sends a test picture in real time.
func (r *rig) encode(url string, args ...string) *encoder {
	r.t.Helper()
	return r.encodeTo("flv", url, args...)
}

func (r *rig) encodeTo(format, url string, args ...string) *encoder {
	r.t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		r.t.Skip("no ffmpeg")
	}
	if len(args) == 0 {
		args = []string{"-c:v", "libx264", "-preset", "ultrafast", "-tune", "zerolatency", "-b:v", "1M", "-g", "60", "-c:a", "aac"}
	}
	a := append([]string{"-hide_banner", "-loglevel", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=30", "-re", "-f", "lavfi", "-i", "sine=sample_rate=48000"}, args...)
	x := &encoder{cmd: exec.Command("ffmpeg", append(a, "-f", format, url)...), end: make(chan error, 1)}
	x.cmd.Stderr = &x.out
	if err := x.cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	go func() { x.end <- x.cmd.Wait() }()
	r.t.Cleanup(func() { x.cmd.Process.Kill() })
	return x
}

func (x *encoder) stop() {
	x.cmd.Process.Signal(os.Interrupt)
	<-x.end
}

func (r *rig) url(key string) string { return "rtmp://" + r.e.VideoAddr() + "/live/" + key }

func (r *rig) status() stationStatus { return r.s.station("tv1").status() }

var variantRE = regexp.MustCompile(`(?m)^/\S+$`)

// open does what a player does first and returns the address of the media playlist.
func (r *rig) open(path string) string {
	r.t.Helper()
	code, text := r.get(path)
	u := variantRE.FindString(text)
	if code != 200 || u == "" {
		r.t.Fatal(code, text)
	}
	return u
}

func (r *rig) records(name string) (list []map[string]any) {
	r.t.Helper()
	b, _, err := r.s.spool(name).Read(events.Cursor{}, 1<<20)
	if err != nil {
		r.t.Fatal(err)
	}
	for line := range bytes.Lines(b) {
		m := map[string]any{}
		if err := json.Unmarshal(line, &m); err != nil {
			r.t.Fatal(err)
		}
		list = append(list, m)
	}
	return
}

func TestStreamFFmpeg(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(nil), nil)
	if code, _ := r.get("/tv1/live.m3u8"); code != 404 {
		t.Error("on air without an encoder:", code)
	}
	if code, _ := r.get("/radyo1"); code != 404 {
		t.Error(code)
	}
	x := r.encode(r.url("tv1_" + testKey))
	r.wait("the stream", func() bool { code, _ := r.get("/tv1/live.m3u8"); return code == 200 })
	st := r.status()
	if st.State != Live || st.Width != 640 || st.Height != 360 || !st.Sound || !strings.HasPrefix(st.Encoder, "Lavf") || st.Encrypted || st.Protocol != "rtmp" {
		t.Errorf("%+v", st)
	}

	// An ordinary player.
	media := r.open("/tv1/live.m3u8")
	r.wait("four segments", func() bool { _, text := r.get(media); return strings.Count(text, "#EXTINF") >= 4 })
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,width", "-of", "csv=p=0", r.base+"/tv1/live.m3u8").CombinedOutput()
	if err != nil || !strings.Contains(string(out), "h264,640") || !strings.Contains(string(out), "aac") {
		t.Error(err, string(out))
	}

	// A player with low latency waits for each part.
	low := r.open("/tv1/live.m3u8?low=1")
	if !strings.HasSuffix(low, "/low.m3u8") {
		t.Fatal(low)
	}
	_, text := r.get(low)
	hint := regexp.MustCompile(`PRELOAD-HINT:TYPE=PART,URI="(\d+)\.(\d+)\.m4s"`).FindStringSubmatch(text)
	if hint == nil {
		t.Fatal(text)
	}
	begin := time.Now()
	code, body := r.get(low[:strings.LastIndex(low, "/")+1] + hint[1] + "." + hint[2] + ".m4s")
	if code != 200 || !strings.Contains(body[:200], "moof") || time.Since(begin) > 2*time.Second {
		t.Error("the announced part:", code, len(body), time.Since(begin))
	}
	seq, _ := strconv.Atoi(hint[1])
	code, text = r.get(fmt.Sprintf("%s?_HLS_msn=%d&_HLS_part=1", low, seq+1))
	if code != 200 || !strings.Contains(text, fmt.Sprintf("%d.1.m4s", seq+1)) {
		t.Error("blocking request:", code, text)
	}
	if code, _ := r.get(fmt.Sprintf("%s?_HLS_msn=%d", low, seq+100)); code != 400 {
		t.Error("far ahead:", code)
	}

	if n := len(r.s.viewerList("tv1")); n != 3 || r.status().Listeners != 3 {
		t.Error(n, "viewers")
	}
	// One says goodbye, one is sent away.
	a, err := r.client.Post(r.base+regexp.MustCompile(`/main/.*`).ReplaceAllString(low, "/leave"), "", nil)
	if err != nil || a.StatusCode != 204 {
		t.Error(a, err)
	}
	if n := len(r.s.viewerList("tv1")); n != 2 {
		t.Error(n, "viewers after one has left")
	}
	r.get(media)
	for _, v := range r.s.viewerList("tv1") {
		if v.IP != "127.0.0.1" || v.Bytes == 0 {
			t.Errorf("%+v", v)
		}
		if !r.s.kickViewer("tv1", v.ID) {
			t.Error("kick")
		}
	}
	if code, _ := r.get(media); code != 403 {
		t.Error("a viewer who was sent away comes back:", code)
	}

	// The encoder ends: viewers get the rest, then the station is off air.
	x.stop()
	r.wait("the end", func() bool { return r.status().State == Hold })
	if code, _ := r.get("/tv1/live.m3u8"); code != 200 {
		t.Error("cut off at once:", code)
	}
	r.wait("the records", func() bool { // the spool writes a moment later
		access, _ := json.Marshal(r.records("access"))
		return bytes.Contains(access, []byte(`"reason":"eof"`)) && strings.Count(fmt.Sprint(r.records("stats")), "session:") >= 3
	})
	secret := strings.Split(media, "/")[3]
	for _, name := range []string{"access", "stats"} {
		raw, _ := json.Marshal(r.records(name))
		if bytes.Contains(raw, []byte(testKey)) || bytes.Contains(raw, []byte(secret)) {
			t.Error("a secret is in", name)
		}
		if name == "stats" && bytes.Contains(raw, []byte("127.0.0.1")) {
			t.Error("an address is in the statistics")
		}
	}
	var source map[string]any
	for _, m := range r.records("access") {
		if m["service"] == "source" && m["phase"] == "close" {
			source = m
		}
	}
	if source == nil || source["reason"] != "eof" || source["src_ip"] != "127.0.0.1" || source["account"] != "tv1/source" || source["method"] != "RTMP" || source["bytes_received"].(float64) < 1e5 {
		t.Error(source)
	}
	kinds := map[string]int{}
	for _, m := range r.records("stats") {
		if s, ok := m["session"].(map[string]any); ok {
			kinds[s["reason"].(string)]++
			if s["kind"] != "video" || s["mount"] != "video" {
				t.Error(s)
			}
		}
	}
	if kinds["client_gone"] != 1 || kinds["kicked"] != 2 {
		t.Error(kinds)
	}
}

func TestSecureAndReconnectFFmpeg(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(nil), func(c *Config) { c.Hold = 3 * time.Second })
	secure := "rtmps://" + r.e.SecureAddr() + "/live/tv1_" + testKey
	x := r.encode(secure)
	r.wait("the stream", func() bool { return r.status().State == Live })
	if st := r.status(); !st.Encrypted {
		t.Errorf("%+v", st)
	}
	// HTTPS works on the same port.
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	if a, err := c.Get("https://" + r.e.SecureAddr() + "/tv1/status.json"); err != nil || a.StatusCode != 200 {
		t.Error(a, err)
	}
	r.wait("segments", func() bool { _, _, ok := r.s.station("tv1").live.Ready(); return ok })
	media := r.open("/tv1/live.m3u8")

	// The line breaks and the encoder comes back: the same session goes on.
	x.cmd.Process.Kill()
	r.wait("the loss", func() bool { return r.status().State == Hold })
	r.encode(secure)
	r.wait("the return", func() bool { _, text := r.get(media); return strings.Contains(text, "#EXT-X-DISCONTINUITY\n") })

	// A second encoder replaces the first.
	old := r.s.station("tv1").src
	x = r.encode(r.url("tv1_" + testKey))
	r.wait("the replacement", func() bool {
		_, src := r.s.station("tv1").state()
		return src != nil && src != old && src.running.Load()
	})
	if *old.reason.Load() != "replaced" {
		t.Error(*old.reason.Load())
	}

	// A new key ends the stream, then the station is off air.
	h, _ := auth.HashPassword("baska")
	r.apply(snapshot(func(s *config.Snapshot) { s.Stations[0].SourcePasswordHash = h }))
	r.wait("the end", func() bool { return r.status().State == Idle })
	if code, _ := r.get(media); code != 404 {
		t.Error("still on air:", code)
	}
	// Without video stations the port is closed.
	r.apply(snapshot(func(s *config.Snapshot) { s.Stations = s.Stations[1:] }))
	if a := r.e.VideoAddr(); a != "" {
		t.Error("the port is open:", a)
	}
	if code, _ := r.get("/tv1/status.json"); code != 404 {
		t.Error(code)
	}
}

func TestRefusedEncodersFFmpeg(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(func(s *config.Snapshot) { s.Limits.AuthFailures = 5 }), nil)
	refused := func(want, code string, url string, args ...string) {
		t.Helper()
		x := r.encode(url, args...)
		select {
		case <-x.end:
		case <-time.After(30 * time.Second):
			t.Fatal("not refused:", code)
		}
		if want != "" && !strings.Contains(x.out.String(), want) {
			t.Errorf("%s: %s", code, x.out.String())
		}
		if p := r.status().Problem; code != "" && (p == nil || p.Code != code) {
			t.Errorf("want %s, got %+v", code, p)
		}
	}
	refused("The stream key is wrong", "wrong_key", r.url("tv1_falsch"))
	refused("The stream key is wrong", "", r.url("yok_falsch"))
	refused("The stream key is wrong", "", r.url("radyo1_"+testKey))
	refused("", "codec", r.url("tv1_"+testKey), "-c:v", "flv1", "-c:a", "aac")
	refused("", "codec", r.url("tv1_"+testKey), "-c:v", "libx264", "-c:a", "libmp3lame", "-ar", "44100")
	refused("", "bitrate", r.url("tv1_"+testKey), "-c:v", "libx264", "-preset", "ultrafast", "-vf", "noise=alls=100:allf=t", "-qp", "0", "-c:a", "aac")
	for range 5 {
		refused("", "", r.url("tv1_falsch"))
	}
	refused("Too many attempts", "blocked", r.url("tv1_"+testKey))
}

// fake puts a running stream into the station without an encoder.
func (r *rig) fake() {
	r.t.Helper()
	x := r.encode(r.url("tv1_" + testKey))
	r.wait("the stream", func() bool { _, _, ok := r.s.station("tv1").live.Ready(); return ok })
	r.t.Cleanup(x.stop)
}

func TestLimitsFFmpeg(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(func(s *config.Snapshot) { s.Limits.MaxViewers = 5 }), nil)
	r.fake()
	limit := func(change func(*config.Snapshot), before int) {
		t.Helper()
		r.apply(snapshot(change))
		for range before {
			if code, text := r.get(r.open("/tv1/live.m3u8")); code != 200 {
				t.Fatal(code, text)
			}
		}
		if code, _ := r.get(r.open("/tv1/live.m3u8")); code != 503 {
			t.Error("no limit:", code)
		}
		r.s.endViewers(r.s.station("tv1"), "test")
	}
	limit(func(s *config.Snapshot) { s.Limits.MaxViewers = 5 }, 5)
	limit(func(s *config.Snapshot) { s.Stations[0].MaxListeners = 2 }, 2)
	limit(func(s *config.Snapshot) { s.Limits.MaxListenersPerIP = 3 }, 3)
	limit(func(s *config.Snapshot) { s.Stations[0].NoNewListeners = true }, 0)
	r.s.rate.mbps.Store(1000)
	r.s.applyMu.Lock() // holds nothing up, only documents that tick may overwrite the value
	r.s.applyMu.Unlock()
	if r.s.viewers.n != 0 {
		t.Error(r.s.viewers.n, "viewers are left over")
	}
}

func TestStrangers(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(nil), nil)
	sid := r.s.newSession()
	for path, want := range map[string]int{
		"/tv1/hls/" + sid + "/main/media.m3u8": 404, "/tv1/hls/" + sid + "x/main/media.m3u8": 404, "/tv1/hls/AAAA/main/media.m3u8": 404,
		"/tv1/hls/" + sid + "/other/media.m3u8": 404, "/tv1/hls/" + sid + "/main/1.m4s": 404, "/tv1/hls/" + sid + "/main/1.-5.m4s": 404, "/tv1/hls/" + sid + "/main/init-1.mp4": 404,
		"/tv1/hls/" + sid + "/main/low.m3u8?_HLS_msn=x": 400, "/tv1/hls/": 404, "/tv1/logo": 404, "/tv1/none": 404, "/.live": 404, "/video-assets/../page.go": 400,
		"/video-assets/video.js": 200, "/tv1": 200, "/TV1": 200, "/tv1/player": 200, "/tv1/status.json": 200,
	} {
		if code, _ := r.get(path); code != want {
			t.Error(path, code, "want", want)
		}
	}
	if _, text := r.get("/tv1"); !strings.Contains(text, "Hakkında &lt;b&gt;metin") || strings.Contains(text, "<no value>") {
		t.Error("page:", text)
	}
	a, err := r.client.PostForm(r.base+"/tv1/status.json", url.Values{})
	if err != nil || a.StatusCode != 405 {
		t.Error(a, err)
	}
	// The sockets do not trust anybody who does not introduce himself.
	c := http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return net.Dial("unix", filepath.Join(r.run, videolink.PublicSocket))
	}}}
	if a, err := c.Get("http://x/tv1"); err != nil || a.StatusCode != 403 {
		t.Error(a, err)
	}
	// A connection that says nothing useful is closed.
	for _, text := range []string{"\x03" + strings.Repeat("x", 5000), "GET / HTTP/1.0\r\n\r\n"} {
		conn, err := net.Dial("tcp", r.e.VideoAddr())
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(conn, text)
		conn.SetDeadline(time.Now().Add(12 * time.Second))
		if _, err := io.Copy(io.Discard, conn); err != nil && !strings.Contains(err.Error(), "reset") {
			t.Error(err)
		}
		conn.Close()
	}
	if st := r.status(); st.State != Idle || st.Problem != nil {
		t.Errorf("%+v", st)
	}
}

func TestRestartKeepsConfiguration(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(nil), nil)
	hash := *r.s.configHash.Load()
	if hash == "" {
		t.Error("no hash")
	}
	r.s.Close()
	s, err := New(r.s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	if s.station("tv1") == nil || s.station("radyo1") != nil {
		t.Error("stations are missing")
	}
	s.access.Close()
	s.stats.Close()
	code, text := r.get("/tv1")
	if code != 502 || !strings.Contains(text, "not reachable") {
		t.Error(code, text)
	}
}
