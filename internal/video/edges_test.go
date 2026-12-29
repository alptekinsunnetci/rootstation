package video

import (
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/cluster"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/engine"
	"rootstation.com/broadcast-server/internal/videolink"
)

// withEdge adds an edge server to r.
func withEdge(t *testing.T, r *rig, change func(*config.Snapshot)) (edge *engine.Engine, base string) {
	t.Helper()
	ec := &config.Engine{Edge: true, ServerID: "kenar1", Listen: []string{"127.0.0.1:0"}, Internal: "127.0.0.1:0", DataDir: filepath.Join(t.TempDir(), "edge"), ClusterListen: []string{"127.0.0.1:0"}}
	if err := ec.SetDefaults("."); err != nil {
		t.Fatal(err)
	}
	x, err := engine.New(ec)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(x.Close)
	if err := x.Start(); err != nil {
		t.Fatal(err)
	}
	base = "http://" + x.Addr()
	token := cluster.NewToken()
	s := snapshot(change)
	s.Cluster.Edges = []config.Edge{{ID: "kenar1", URL: base, TokenHash: cluster.TokenHash(token)}}
	r.apply(s)
	var st struct {
		Fingerprint string `json:"fingerprint"`
	}
	a, err := http.Get("http://" + r.e.InternalAddr() + "/v1/status")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Body.Close()
	json.NewDecoder(a.Body).Decode(&st)
	es := snapshot(nil)
	es.Stations[0].Video, es.Stations[0].SourcePasswordHash = nil, ""
	es.Cluster.Origin = &cluster.Peer{Address: r.e.ClusterAddr(), Fingerprint: st.Fingerprint, Token: token}
	if err := x.Apply(es); err != nil {
		t.Fatal(err)
	}
	return x, base
}

func TestEdgeFFmpeg(t *testing.T) {
	r := start(t, snapshot(nil), nil)
	_, edge := withEdge(t, r, func(s *config.Snapshot) { s.Stations[0].MaxListeners = 40 })
	enc := r.encode(r.url("tv1_" + testKey))
	r.wait("on air", func() bool { _, _, ok := r.s.station("tv1").live.Ready(); return ok })

	direct := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	r.wait("redirect", func() bool {
		a, err := direct.Get(r.base + "/tv1/live.m3u8?low=1")
		if err != nil {
			t.Fatal(err)
		}
		a.Body.Close()
		return a.StatusCode == 302 && a.Header.Get("Location") == edge+"/tv1/live.m3u8?low=1"
	})
	fetch := func(u string) (int, string) {
		a, err := r.client.Get(u)
		if err != nil {
			t.Error(err)
			return 0, ""
		}
		defer a.Body.Close()
		b, _ := io.ReadAll(a.Body)
		return a.StatusCode, string(b)
	}
	// Thirty viewers watch for a while, as a player with low latency does.
	const viewers = 30
	before := r.s.lineOut.Load()
	partRE := regexp.MustCompile(`URI="((\d+)\.(\d+)\.m4s)"`)
	var wg sync.WaitGroup
	var mu sync.Mutex
	got := map[string]string{}
	total := int64(0)
	stop := time.Now().Add(6 * time.Second)
	for range viewers {
		wg.Go(func() {
			code, text := fetch(r.base + "/tv1/live.m3u8?low=1")
			list := variantRE.FindString(text)
			if code != 200 || list == "" {
				t.Error("main playlist", code, text)
				return
			}
			dir := edge + strings.TrimSuffix(list, "low.m3u8")
			query, sum := "", int64(0)
			for time.Now().Before(stop) {
				code, text := fetch(edge + list + query)
				sum += int64(len(text))
				parts := partRE.FindAllStringSubmatch(text, -1)
				if code != 200 || len(parts) == 0 {
					t.Error("playlist", code, text)
					return
				}
				next := parts[len(parts)-1] // the one that is announced
				code, data := fetch(dir + next[1])
				sum += int64(len(data))
				if code != 200 {
					t.Error("part", next[1], code)
					return
				}
				mu.Lock()
				if old, ok := got[next[1]]; ok && old != data {
					t.Error("different pieces with the same name", next[1])
				}
				got[next[1]] = data
				mu.Unlock()
				query = "?_HLS_msn=" + next[2] + "&_HLS_part=" + next[3]
			}
			mu.Lock()
			total += sum
			mu.Unlock()
		})
	}
	wg.Wait()
	line := r.s.lineOut.Load() - before
	t.Logf("%d viewers got %d bytes in %d pieces, the main server sent %d", viewers, total, len(got), line)
	if len(got) < 8 || line*10 > total {
		t.Error("the edge does not share what it has fetched")
	}
	if n := r.status().Listeners; n != viewers {
		t.Error("viewers", n)
	}
	r.wait("bytes of the edge", func() bool { return r.status().BytesOut >= total })

	// The limit counts everybody.
	for range 10 {
		_, text := fetch(edge + "/tv1/live.m3u8")
		if code, _ := fetch(edge + variantRE.FindString(text)); code != 200 {
			t.Fatal("a viewer within the limit", code)
		}
	}
	_, text := fetch(edge + "/tv1/live.m3u8")
	if code, _ := fetch(edge + variantRE.FindString(text)); code != 503 {
		t.Error("a viewer too many", code)
	}

	// Somebody who is sent away stays away.
	r.s.sweep(time.Now().Add(time.Minute))
	_, text = fetch(edge + "/tv1/live.m3u8")
	list := variantRE.FindString(text)
	if code, _ := fetch(edge + list); code != 200 {
		t.Fatal(code)
	}
	all := r.s.viewerList("tv1")
	if len(all) != 1 || all[0].Server != "kenar1" || all[0].IP != "127.0.0.1" {
		t.Fatalf("%+v", all)
	}
	r.s.kickViewer("tv1", all[0].ID)
	r.wait("kicked", func() bool { code, _ := fetch(edge + list); return code == 403 })

	for _, p := range []string{"/tv1", "/tv1/player", "/tv1/status.json", "/tv1/hls/x/main/low.m3u8", "/tv1/hls/x/main/../../y", "/.edge/live/tv1/main/media.m3u8", "/video-assets/video.js"} {
		if code, _ := fetch(edge + p); code != 404 {
			t.Error(p, code)
		}
	}
	// Visitors cannot speak for an edge.
	for _, base := range []string{r.base, edge} {
		req, _ := http.NewRequest("GET", base+"/.edge/live/tv1/main/media.m3u8", nil)
		req.Header.Set(videolink.EdgeHeader, "kenar1")
		a, err := r.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if a.Body.Close(); a.StatusCode != 404 {
			t.Error("forged header", a.StatusCode)
		}
	}
	if _, page := r.get("/tv1"); page == "" {
		t.Error("no page")
	}
	a, _ := r.client.Get(r.base + "/tv1")
	a.Body.Close()
	if csp := a.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "connect-src 'self' "+edge+";") {
		t.Error(csp)
	}
	enc.stop()
	r.s.sweep(time.Time{})
	found := 0
	for _, x := range r.records("access") {
		if u, _ := x["url"].(string); x["server_id"] == "kenar1" && x["phase"] == "close" && u == "/tv1/hls/main/low.m3u8" {
			found++
		}
	}
	if found != viewers {
		t.Error("access records", found)
	}
}

// When the edge fails, viewers get the stream from the main server.
func TestEdgeGoneFFmpeg(t *testing.T) {
	r := start(t, snapshot(nil), nil)
	x, edge := withEdge(t, r, nil)
	r.encode(r.url("tv1_" + testKey))
	where := func() string {
		a, err := r.client.Get(r.base + "/tv1/live.m3u8")
		if err != nil {
			return ""
		}
		defer a.Body.Close()
		if a.StatusCode != 200 {
			return ""
		}
		return "http://" + a.Request.URL.Host
	}
	r.wait("through the edge", func() bool { return where() == edge })
	x.Close()
	r.wait("from the main server", func() bool { return where() == r.base })
}
