package engine

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/events"
)

func TestTrustedAPI(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	api := httptest.NewServer(e.internalHandler(true))
	defer api.Close()
	fillHLS(t, e, "/radyo1/canli", audio.MP3, 30)
	p := listen(t, e, "/radyo1/canli", audio.MP3, false)
	_, master, _ := get(t, "http://"+e.Addr()+"/radyo1/canli/hls.m3u8")
	lines := strings.Split(strings.TrimSpace(master), "\n")
	media := "http://" + e.Addr() + lines[len(lines)-1]
	get(t, media)

	call := func(method, path, body string) (int, string) {
		req, _ := http.NewRequest(method, api.URL+path, strings.NewReader(body))
		r, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.StatusCode, string(b)
	}
	var list []listenerInfo
	_, b := call("GET", "/v1/listeners?station=radyo1", "")
	json.Unmarshal([]byte(b), &list)
	if len(list) != 2 || list[0].IP != "127.0.0.1" {
		t.Fatal(b)
	}
	for _, l := range list {
		if s, _ := call("DELETE", "/v1/listeners/radyo2/"+l.ID, ""); s != 404 {
			t.Fatal("kicked through another station")
		}
		if s, _ := call("DELETE", "/v1/listeners/radyo1/"+l.ID, ""); s != 204 {
			t.Fatal(s)
		}
	}
	<-p.done
	if s, _, _ := get(t, media); s != 503 {
		t.Fatal("kicked HLS session continues", s)
	}
	waitFor(t, "counters", func() bool { return e.metrics.listeners.Load() == 0 && e.lookup("/radyo1").listenerCount() == 0 })

	s := baseSnapshot()
	s.Blocks = []config.Block{{Prefix: netip.MustParsePrefix("127.0.0.0/8"), Until: time.Now().Add(time.Hour)}}
	cfg, _ := json.Marshal(s)
	if st, b := call("PUT", "/v1/config", string(cfg)); st != 204 {
		t.Fatal(st, b)
	}
	if s, _, _ := get(t, "http://"+e.Addr()+"/radyo1/canli"); s != 403 {
		t.Fatal("block ignored", s)
	}
	if _, b := call("GET", "/v1/status", ""); !strings.Contains(b, `"config_hash":"`) || strings.Contains(b, `"config_hash":""`) {
		t.Fatal(b)
	}
}

func TestPlayerPage(t *testing.T) {
	t.Parallel()
	s := baseSnapshot()
	s.Stations[0].Name = `<script>alert(1)</script>`
	s.Stations[0].Player = config.Player{Accent: "#ffcc00", Logo: "logo.png"}
	e := startEngine(t, s, func(c *config.Engine) {
		os.MkdirAll(c.FallbackDir, 0o755)
		os.WriteFile(filepath.Join(c.FallbackDir, "logo.png"), []byte("<svg onload=alert(1)>"), 0o600)
	})
	base := "http://" + e.Addr()
	code, body, h := get(t, base+"/radyo1/player")
	if code != 200 || strings.Contains(body, "<script>alert") || !strings.Contains(body, "#ffcc00") || !strings.Contains(h.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatal(code, body)
	}
	if code, _, _ := get(t, base+"/radyo1/logo"); code != 404 {
		t.Fatal("a non-image was served as logo")
	}
	if code, js, _ := get(t, base+"/player-assets/player.js"); code != 200 || !strings.Contains(js, "icecast") {
		t.Fatal(code)
	}
	if code, body, _ := get(t, base+"/radyo1/nowplaying.json"); code != 200 || !strings.Contains(body, `"online":false`) {
		t.Fatal(code, body)
	}
	for _, p := range []string{"/player-assets/../engine.go", "/yok/player"} {
		if code, _, _ := get(t, base+p); code != 404 && code != 400 {
			t.Fatal(p, code)
		}
	}
}

func TestPanelAccountIsRecordedNotLeaked(t *testing.T) {
	t.Parallel()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(accountHeader, "user:7")
		io.WriteString(w, "ok")
	}))
	defer panel.Close()
	s := baseSnapshot()
	s.TLS.PanelDomain = "panel.test.local"
	e := startEngine(t, s, func(c *config.Engine) { c.PanelUpstream = strings.TrimPrefix(panel.URL, "http://") })
	req, _ := http.NewRequest("GET", "http://"+e.Addr()+"/api/v1/me", nil)
	req.Host = "panel.test.local"
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	if r.Header.Get(accountHeader) != "" {
		t.Fatal("account header leaked")
	}
	e.Close()
	raw, _, _ := e.access.Read(events.Cursor{}, 1<<20)
	if !strings.Contains(string(raw), `"account":"user:7"`) || !strings.Contains(string(raw), `"service":"panel"`) {
		t.Fatal(string(raw))
	}
}
