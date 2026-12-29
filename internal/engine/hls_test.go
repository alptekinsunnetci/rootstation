package engine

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
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/stream"
)

// fillHLS pushes seconds of audio at once, so tests need not wait for segments.
func fillHLS(t *testing.T, e *Engine, path string, codec audio.Codec, seconds int) {
	t.Helper()
	m := e.lookup(path)
	src := &stream.Source{ID: "test", ContentType: codec.ContentType(), Started: time.Now(), Kick: func() {}}
	if err := m.Attach(src); err != nil {
		t.Fatal(err)
	}
	spf := 1152
	if codec == audio.AAC {
		spf = 1024
	}
	ch := stream.Chunker{Target: chunkDuration}
	for i := range uint32(seconds * 44100 / spf) {
		f := audio.Frame{Data: audio.SynthFrame(codec, 128, 1, i), Samples: spf, Format: audio.Format{Codec: codec, SampleRate: 44100, Channels: 2}}
		for _, c := range ch.Add(f) {
			if c != nil {
				m.Push(src, c)
			}
		}
	}
}

func get(t *testing.T, url string) (int, string, http.Header) {
	t.Helper()
	r, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b), r.Header
}

func TestHLSSession(t *testing.T) {
	t.Parallel()
	snap := baseSnapshot()
	snap.Stations[0].Mounts[0].GiveUp = 60 // on a busy computer the test can take longer than the usual second
	e := startEngine(t, snap, func(c *config.Engine) { c.TrustedProxies = []string{"127.0.0.1/32"} })
	base := "http://" + e.Addr()
	if s, _, _ := get(t, base+"/radyo1/canli/hls.m3u8"); s != 404 {
		t.Fatal("offline playlist", s)
	}
	fillHLS(t, e, "/radyo1/canli", audio.AAC, 40)
	s, master, _ := get(t, base+"/radyo1/hls.m3u8") // through the alias
	if s != 200 || !strings.Contains(master, `CODECS="mp4a.40.2"`) {
		t.Fatal(s, master)
	}
	media := regexp.MustCompile(`(?m)^/.*$`).FindString(master)
	m := e.lookup("/radyo1/canli")
	if m.listenerCount() != 0 {
		t.Fatal("the master playlist alone must not count as a listener")
	}
	s, list, _ := get(t, base+media)
	if s != 200 || strings.Count(list, "#EXTINF") != 5 || !strings.Contains(list, "#EXT-X-TARGETDURATION:6\n") {
		t.Fatal(s, list)
	}
	var last uint32
	seen := false
	for _, seg := range regexp.MustCompile(`(?m)^\d+\.aac.*$`).FindAllString(list, -1) {
		s, body, h := get(t, base+"/radyo1/canli/hls/"+seg)
		if s != 200 || h.Get("Content-Type") != "audio/aac" {
			t.Fatal(s, h)
		}
		p := audio.NewParser(audio.AAC)
		p.Write([]byte(body), func(f audio.Frame) {
			_, n, _ := audio.SynthInfo(audio.AAC, f.Data)
			if seen && n != last+1 {
				t.Errorf("frame %d after %d", n, last)
			}
			seen, last = true, n
		})
	}
	get(t, base+media)
	if m.listenerCount() != 1 || e.metrics.listeners.Load() != 1 {
		t.Fatal("one session must be one listener", m.listenerCount())
	}
	// The same session from another address continues under a new access record.
	req, _ := http.NewRequest("GET", base+media, nil)
	req.Header.Set("X-Forwarded-For", "203.0.113.9")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if s, body, _ := get(t, base+"/radyo1/canli/hls/media.m3u8?s=AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"); s != 200 || !strings.Contains(body, "STREAM-INF") {
		t.Fatal("a forged session id must lead back to the master playlist", s, body)
	}
	e.sweepHLS(time.Now().Add(time.Second))
	if m.listenerCount() != 0 || e.metrics.listeners.Load() != 0 {
		t.Fatal("session not expired")
	}
	e.Close()
	raw, _, _ := e.access.Read(events.Cursor{}, 1<<20)
	ips, sent := []string{}, int64(0)
	for line := range bytes.Lines(raw) {
		var a events.Access
		json.Unmarshal(line, &a)
		if a.Service == "hls" && a.Phase == "close" && a.Status == 200 && a.BytesSent > 0 {
			ips = append(ips, a.SrcIP)
			sent += a.BytesSent
			if strings.Contains(a.URL, "?s=") && !strings.Contains(a.URL, "REDACTED") {
				t.Error("session id leaked into the access record")
			}
		}
	}
	if strings.Join(ips, " ") != "127.0.0.1 203.0.113.9" || sent < 400000 {
		t.Fatalf("records %v, %d bytes\n%s", ips, sent, raw)
	}
}

func TestHLSFFmpegPlayback(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	for _, c := range []struct{ name, encoder, format, mime string }{
		{"mp3", "libmp3lame", "mp3", "audio/mpeg"}, {"aac", "aac", "adts", "audio/aac"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := startEngine(t, baseSnapshot(), nil)
			enc := exec.Command("ffmpeg", "-loglevel", "error", "-re", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
				"-ac", "2", "-c:a", c.encoder, "-b:a", "128k", "-f", c.format, "-content_type", c.mime,
				"icecast://source:"+testPassword+"@"+e.Addr()+"/radyo1/canli")
			if err := enc.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { enc.Process.Kill(); enc.Wait() }()
			m := e.lookup("/radyo1/canli")
			for end := time.Now().Add(25 * time.Second); len(m.hls.Playlist().Segments) < 2; time.Sleep(50 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("no segments")
				}
			}
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			out, err := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "warning", "-xerror",
				"-i", "http://"+e.Addr()+"/radyo1/canli/hls.m3u8", "-t", "15", "-f", "null", "-").CombinedOutput()
			// ffmpeg's own MP3 HLS reader misplaces a frame around the mandatory
			// ID3 tag and complains about it. Our segments are checked frame by
			// frame in TestHLSSession and TestHLSSegments.
			out = regexp.MustCompile(`(?m)^.*non monotonically increasing dts.*$`).ReplaceAll(out, nil)
			if err != nil || strings.Contains(string(out), "rror") || strings.Contains(string(out), "nvalid") {
				t.Errorf("%v\n%s", err, out)
			}
		})
	}
}

func selfSigned(t *testing.T, names ...string) (certFile, keyFile string, pool *x509.CertPool) {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: names[0]}, DNSNames: names,
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	kb, _ := x509.MarshalPKCS8PrivateKey(key)
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "c.crt"), filepath.Join(dir, "c.key")
	cp := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	os.WriteFile(certFile, cp, 0o600)
	os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kb}), 0o600)
	pool = x509.NewCertPool()
	pool.AppendCertsFromPEM(cp)
	return
}

func TestHTTPS(t *testing.T) {
	t.Parallel()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Host+" "+r.Header.Get("X-Forwarded-Proto")+" "+r.Header.Get("X-Forwarded-For"))
	}))
	defer panel.Close()
	cert, key, pool := selfSigned(t, "yayin.test.local", "panel.test.local")
	s := baseSnapshot()
	s.TLS = config.TLS{StreamDomain: "yayin.test.local", PanelDomain: "panel.test.local"}
	e := startEngine(t, s, func(c *config.Engine) {
		c.TLS = config.TLSPorts{Listen: []string{"127.0.0.1:0"}, HTTPListen: []string{"127.0.0.1:0"}, CertFile: cert, KeyFile: key}
		c.PanelUpstream = strings.TrimPrefix(panel.URL, "http://")
	})
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	tlsAddr, plain80 := e.tlsAddrs[0].String(), e.addrs[1].String()
	client := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}, DialContext: func(ctx context.Context, n, a string) (net.Conn, error) {
			if strings.HasSuffix(a, ":443") {
				a = tlsAddr
			} else {
				a = plain80
			}
			return (&net.Dialer{}).DialContext(ctx, n, a)
		}},
	}
	r, err := client.Get("https://yayin.test.local/radyo1/canli")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	parser, want, bad := audio.NewParser(audio.MP3), uint32(0), 0
	buf := make([]byte, 100000)
	if _, err := io.ReadFull(r.Body, buf); err != nil {
		t.Fatal(err)
	}
	first := true
	parser.Write(buf, func(f audio.Frame) {
		_, n, _ := audio.SynthInfo(audio.MP3, f.Data)
		if !first && n != want {
			bad++
		}
		first, want = false, n+1
	})
	if bad > 0 || first {
		t.Fatal("broken audio over TLS")
	}

	if r, err = client.Get("https://panel.test.local/x"); err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(r.Body)
	if string(b) != "panel.test.local https 127.0.0.1" {
		t.Fatalf("panel proxy: %s", b)
	}
	if r, err = client.Get("http://yayin.test.local/radyo1/canli?a=b"); err != nil || r.StatusCode != 308 || r.Header.Get("Location") != "https://yayin.test.local/radyo1/canli?a=b" {
		t.Fatal(err, r)
	}
	if r, err = client.Get("http://evil.example/"); err != nil || r.StatusCode != 404 {
		t.Fatal(err, r)
	}
	req, _ := http.NewRequest("PUT", "http://yayin.test.local/radyo1/canli", strings.NewReader("x"))
	req.SetBasicAuth("source", testPassword)
	if r, err = client.Do(req); err != nil || r.StatusCode != 403 {
		t.Fatal("a source may not log in on port 80 while HTTPS is on", err, r)
	}

	// An encoder with the legacy protocol inside TLS.
	c, err := tls.Dial("tcp", tlsAddr, &tls.Config{RootCAs: pool, ServerName: "yayin.test.local"})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "SOURCE /radyo1/yedek ICE/1.0\r\n"+basic(testPassword)+"\r\n")
	reply := make([]byte, 12)
	if _, err := io.ReadFull(c, reply); err != nil || string(reply) != "HTTP/1.0 200" {
		t.Fatal(err, string(reply))
	}
}

// synth makes chunks of numbered AAC frames.
type synth struct {
	n  uint32
	ch stream.Chunker
}

func newSynth(from uint32) *synth { return &synth{from, stream.Chunker{Target: chunkDuration}} }

func (s *synth) chunk() *stream.Chunk {
	for {
		f := audio.Frame{Data: audio.SynthFrame(audio.AAC, 128, 1, s.n), Samples: 1024, Format: audio.Format{Codec: audio.AAC, SampleRate: 44100, Channels: 2}}
		s.n++
		for _, c := range s.ch.Add(f) {
			if c != nil {
				return c
			}
		}
	}
}
