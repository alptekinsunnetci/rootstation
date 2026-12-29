package engine

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/events"
)

func accessRecords(t *testing.T, e *Engine) (out []events.Access) {
	t.Helper()
	var c events.Cursor
	for {
		raw, next, err := e.access.Read(c, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if len(raw) == 0 {
			return out
		}
		c = next
		for line := range bytes.Lines(raw) {
			var a events.Access
			if err := json.Unmarshal(line, &a); err != nil {
				t.Fatal(err)
			}
			out = append(out, a)
		}
	}
}

func TestSmallRequestsDoNotPushOutOthers(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), func(c *config.Engine) { c.SpoolMaxBytes = 1 << 20 })
	c := dial(t, e)
	go io.Copy(io.Discard, c)
	c.SetWriteDeadline(time.Now().Add(20 * time.Second))
	if _, err := io.WriteString(c, strings.Repeat("OPTIONS / HTTP/1.1\r\nHost: x\r\n\r\n", 6000)); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "requests served", func() bool { return e.metrics.unlogged.Load() == 6000-smallPerMin })
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	listen(t, e, "/radyo1/canli", audio.MP3, false)
	e.Close()
	n := map[string]int{}
	for _, a := range accessRecords(t, e) {
		n[a.Service]++
	}
	if n["http"] != smallPerMin || n["source"] != 2 || n["icecast"] != 2 || e.access.Dropped.Load() != 0 {
		t.Fatal(n, e.access.Dropped.Load())
	}
}

func TestCloseRecordsStalledListeners(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), func(c *config.Engine) { c.SendBufferBytes = 4096 })
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	stalled := dial(t, e)
	stalled.(*net.TCPConn).SetReadBuffer(4096)
	io.WriteString(stalled, "GET /radyo1/canli HTTP/1.0\r\n\r\n")
	listen(t, e, "/radyo1/canli", audio.MP3, false)
	m := e.lookup("/radyo1/canli")
	waitFor(t, "both connected", func() bool { return m.listenerCount() == 2 })
	time.Sleep(time.Second) // the write blocks
	start := time.Now()
	e.Close()
	if d := time.Since(start); d > 4*time.Second {
		t.Error("closing took", d)
	}
	closed, sessions := 0, 0
	for _, a := range accessRecords(t, e) {
		if a.Service == "icecast" && a.Phase == "close" {
			closed++
		}
	}
	all, _ := readStats(t, e)
	for _, s := range all {
		if s.Session != nil {
			sessions++
		}
	}
	if closed != 2 || sessions != 2 {
		t.Fatalf("%d records, %d sessions", closed, sessions)
	}
}

func TestAbortedPanelRequestIsRecorded(t *testing.T) {
	t.Parallel()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(accountHeader, "user:7")
		b := make([]byte, 64<<10)
		for {
			if _, err := w.Write(b); err != nil {
				return
			}
		}
	}))
	t.Cleanup(panel.Close)
	s := baseSnapshot()
	s.TLS.PanelDomain = "panel.test.local"
	e := startEngine(t, s, func(c *config.Engine) { c.PanelUpstream = strings.TrimPrefix(panel.URL, "http://") })
	c := dial(t, e)
	io.WriteString(c, "GET /export HTTP/1.1\r\nHost: panel.test.local\r\n\r\n")
	io.CopyN(io.Discard, c, 2<<20)
	c.Close()
	waitFor(t, "a record", func() bool {
		for _, a := range accessRecords(t, e) {
			if a.Service == "panel" && a.Account == "user:7" && a.BytesSent >= 1<<20 {
				return true
			}
		}
		return false
	})
}

// Anybody can pass on the address of an HLS playlist with its session.
func TestSharedHLSLinkCountsEveryListener(t *testing.T) {
	t.Parallel()
	s := baseSnapshot()
	s.Stations[0].MaxListeners = 5
	e := startEngine(t, s, func(c *config.Engine) { c.TrustedProxies = []string{"127.0.0.1/32"} })
	fillHLS(t, e, "/radyo1/canli", audio.AAC, 40)
	base := "http://" + e.Addr()
	_, master, _ := get(t, base+"/radyo1/hls.m3u8")
	media := base + regexp.MustCompile(`(?m)^/.*$`).FindString(master)
	from := func(ip string) int {
		req, _ := http.NewRequest("GET", media, nil)
		req.Header.Set("X-Forwarded-For", ip)
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	// One phone that changes its network stays one listener.
	for _, ip := range []string{"203.0.113.1", "203.0.113.1", "203.0.113.2", "203.0.113.2", "203.0.113.3"} {
		if c := from(ip); c != 200 {
			t.Fatal(c)
		}
	}
	m := e.lookup("/radyo1/canli")
	if n := m.listenerCount(); n != 1 {
		t.Fatal("one moving listener counts as", n)
	}
	refused := 0
	for range 4 {
		for i := range 10 {
			if from(fmt.Sprintf("198.51.100.%d", i+1)) != 200 {
				refused++
			}
		}
	}
	if n := m.listenerCount(); n != 5 || refused < 15 {
		t.Fatalf("%d listeners, %d refused", n, refused)
	}
	e.sweepHLS(time.Now().Add(time.Second))
	if m.listenerCount() != 0 || e.metrics.listeners.Load() != 0 {
		t.Fatal("not all sessions ended")
	}
}

func TestPanelOnlyWithHTTPS(t *testing.T) {
	t.Parallel()
	panel := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("the panel was reached without TLS") }))
	t.Cleanup(panel.Close)
	cert, key, _ := selfSigned(t, "panel.test.local")
	s := baseSnapshot()
	s.TLS = config.TLS{PanelDomain: "panel.test.local"}
	e := startEngine(t, s, func(c *config.Engine) {
		c.TLS = config.TLSPorts{Listen: []string{"127.0.0.1:0"}, HTTPListen: []string{"127.0.0.1:0"}, CertFile: cert, KeyFile: key}
		c.PanelUpstream = strings.TrimPrefix(panel.URL, "http://")
	})
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for method, want := range map[string]int{"GET": 308, "POST": 403} {
		for _, addr := range e.addrs { // the encoder port and port 80
			req, _ := http.NewRequest(method, "http://"+addr.String()+"/giris?a=b", nil)
			req.Host = "panel.test.local"
			r, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			r.Body.Close()
			if l := r.Header.Get("Location"); r.StatusCode != want || want == 308 && l != "https://panel.test.local/giris?a=b" {
				t.Fatal(method, addr, r.StatusCode, l)
			}
		}
	}
}

func TestSlowBodyOnPort80(t *testing.T) {
	t.Parallel()
	cert, key, _ := selfSigned(t, "yayin.test.local")
	s := baseSnapshot()
	s.TLS = config.TLS{StreamDomain: "yayin.test.local"}
	e := startEngine(t, s, func(c *config.Engine) {
		c.TLS = config.TLSPorts{Listen: []string{"127.0.0.1:0"}, HTTPListen: []string{"127.0.0.1:0"}, CertFile: cert, KeyFile: key}
	})
	e.requestTime = time.Second
	c, err := net.Dial("tcp", e.addrs[1].String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	io.WriteString(c, "GET / HTTP/1.1\r\nHost: yayin.test.local\r\nContent-Length: 5\r\n\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, c); err != nil {
		t.Fatal("still open:", err)
	}
}

func TestBrokenEdgeNumbers(t *testing.T) {
	t.Parallel()
	c := startCluster(t, 1, func(s *config.Snapshot) { s.Cluster.Edges[0].MaxListeners = 50 })
	st := c.main.lookup("/radyo1/canli").station
	report := func(now int) int64 {
		c.main.edgeReported("kenar1", edgeReport{Mounts: []edgeMount{{Station: "radyo1", Mount: "canli", Now: now, HLS: now, Joined: -5, Left: -7}, {Station: "radyo1", Mount: "yedek", Now: now}}})
		return st.remote.Load()
	}
	if n := report(1_000_000); n > 50 {
		t.Fatal(n)
	}
	if n := report(-1000); n < 0 {
		t.Fatal(n)
	}
	m := c.main.lookup("/radyo1/canli")
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.joined < 0 || m.left < 0 {
		t.Fatal(m.joined, m.left)
	}
}

// Frames of 8 bytes that claim to last half a second each.
func TestTinyFramesEndTheSource(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	c, line := connectSource(t, e, "SOURCE /radyo1/canli ICE/1.0\r\n"+basic(testPassword)+"Content-Type: audio/aac\r\n")
	if !strings.Contains(line, "200") {
		t.Fatal(line)
	}
	// ADTS: AAC LC, 7350 Hz, mono, 8 bytes, 4 blocks
	h := uint64(0xFFF1)<<40 | uint64(1<<14|12<<10|1<<6)<<24 | uint64(8)<<13 | 0x7FF<<2 | 3
	b := binary.BigEndian.AppendUint64(nil, h)[1:]
	go c.Write(bytes.Repeat(append(b, 0), 4096))
	waitFor(t, "source connected", func() bool { return e.metrics.sources.Load() == 1 })
	waitFor(t, "source refused", func() bool { return e.metrics.sources.Load() == 0 })
	e.Close()
	for _, a := range accessRecords(t, e) {
		if a.Service == "source" && a.Phase == "close" && a.Reason != "no_valid_audio" {
			t.Fatalf("%+v", a)
		}
	}
}
