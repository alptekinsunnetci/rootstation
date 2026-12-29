package engine

import (
	"bytes"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/cluster"
	"rootstation.com/broadcast-server/internal/config"
)

// cable forwards TCP and can be pulled out.
type cable struct {
	ln    net.Listener
	mu    sync.Mutex
	to    string
	conns []net.Conn
	off   bool
}

func newCable(t *testing.T, to string) *cable {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	c := &cable{ln: ln, to: to}
	go func() {
		for {
			a, err := ln.Accept()
			if err != nil {
				return
			}
			c.mu.Lock()
			b, err := net.Dial("tcp", c.to)
			if err != nil || c.off {
				a.Close()
				if err == nil {
					b.Close()
				}
				c.mu.Unlock()
				continue
			}
			c.conns = append(c.conns, a, b)
			c.mu.Unlock()
			go func() { io.Copy(a, b); a.Close() }()
			go func() { io.Copy(b, a); b.Close() }()
		}
	}()
	return c
}

func (c *cable) plug(in bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.off = !in
	for _, x := range c.conns {
		x.Close()
	}
	c.conns = nil
}

type testCluster struct {
	main  *Engine
	edges []*Engine
	cable []*cable
	snap  *config.Snapshot // of the main server
	token []string
}

func startCluster(t *testing.T, n int, change func(main *config.Snapshot)) *testCluster {
	t.Helper()
	c := &testCluster{snap: baseSnapshot()}
	key := cluster.NewToken()
	cl := func(e *config.Engine) { e.ClusterListen = []string{"127.0.0.1:0"} }
	c.main = startEngine(t, baseSnapshot(), cl)
	for i := range n {
		e := startEngine(t, baseSnapshot(), func(e *config.Engine) { cl(e); e.Edge = true; e.ServerID = "kenar" + string(rune('1'+i)) })
		c.edges = append(c.edges, e)
		c.token = append(c.token, cluster.NewToken())
		c.snap.Cluster.Edges = append(c.snap.Cluster.Edges, config.Edge{ID: e.cfg.ServerID, URL: "http://" + e.Addr(), TokenHash: cluster.TokenHash(c.token[i])})
	}
	c.snap.Cluster.HLSKey = key
	if change != nil {
		change(c.snap)
	}
	if err := c.main.Apply(c.snap); err != nil {
		t.Fatal(err)
	}
	for i, e := range c.edges {
		w := newCable(t, c.main.clusterAddrs[0].String())
		c.cable = append(c.cable, w)
		s := baseSnapshot()
		s.Stations[0].Renditions = c.snap.Stations[0].Renditions
		s.Stations[0].Mounts[0].GiveUp = c.snap.Stations[0].Mounts[0].GiveUp
		s.Stations[0].MaxListeners = c.snap.Stations[0].MaxListeners
		s.Cluster = config.Cluster{HLSKey: key, Origin: &cluster.Peer{Address: w.ln.Addr().String(), Fingerprint: c.main.identity.Fingerprint, Token: c.token[i]}}
		if err := e.Apply(s); err != nil {
			t.Fatal(err)
		}
	}
	waitFor(t, "edges online", func() bool {
		return !slices.ContainsFunc(c.main.edgeStatus(), func(s edgeStatus) bool { return !s.Online })
	})
	return c
}

func (c *testCluster) edgeOf(url string) int {
	return slices.IndexFunc(c.edges, func(e *Engine) bool { return strings.HasPrefix(url, "http://"+e.Addr()) })
}

func TestClusterRedirectsAndRelays(t *testing.T) {
	t.Parallel()
	c := startCluster(t, 2, nil)
	if s, _, _ := get(t, "http://"+c.edges[0].Addr()+"/radyo1/canli"); s != 404 {
		t.Fatal("offline stream on an edge", s)
	}
	broadcast(t, c.main, "/radyo1/canli", audio.MP3, 1)
	time.Sleep(offlineFor)
	if s := metadata(t, c.main, "mount=/radyo1/canli&mode=updinfo&song=Şebnem+Ferah+-+Sil+Baştan"); s != 200 {
		t.Fatal(s)
	}
	var ps []*player
	used := map[int]int{}
	for range 6 {
		p := listen(t, c.main, "/radyo1/canli", audio.MP3, true) // follows the redirect
		used[c.edgeOf(p.resp.Request.URL.String())]++
		ps = append(ps, p)
	}
	// A listener who is just connecting may be missing in a report, so 4 to 2 is possible.
	if used[0] < 2 || used[1] < 2 {
		t.Fatal("listeners are not spread evenly", used)
	}
	if n := c.main.lookup("/radyo1/canli").listenerCount(); n != 0 {
		t.Fatal("the main server serves listeners itself", n)
	}
	waitFor(t, "main server counts all listeners", func() bool { return c.main.lookup("/radyo1/canli").totalListeners() == 6 })
	if _, b, _ := get(t, "http://"+c.main.Addr()+"/status-json.xsl?mount=/radyo1/canli"); !strings.Contains(b, `"listeners":6`) {
		t.Fatal(b)
	}
	// The line to the main server breaks for a moment. Nobody may hear it.
	time.Sleep(time.Second)
	c.cable[0].plug(false)
	c.cable[1].plug(false)
	time.Sleep(1500 * time.Millisecond)
	c.cable[0].plug(true)
	c.cable[1].plug(true)
	before := make([]uint32, len(ps))
	for i, p := range ps {
		p.mu.Lock()
		before[i] = p.last[1]
		p.mu.Unlock()
	}
	time.Sleep(4 * time.Second)
	for i, p := range ps {
		p.check(t)
		p.mu.Lock()
		if p.last[1] < before[i]+100 || !strings.Contains(strings.Join(p.titles, "|"), "Şebnem Ferah - Sil Baştan") {
			t.Errorf("listener %d: frame %d after %d, titles %q", i, p.last[1], before[i], p.titles)
		}
		p.mu.Unlock()
	}
	// An encoder must use the main server.
	if _, line := connectSource(t, c.edges[0], "SOURCE /radyo1/canli ICE/1.0\r\n"+basic(testPassword)+"\r\n"); !strings.Contains(line, "403") {
		t.Fatal(line)
	}
}

// When an edge stops, its listeners reach another one through the main server.
func TestClusterEdgeFailure(t *testing.T) {
	t.Parallel()
	c := startCluster(t, 2, nil)
	b := broadcast(t, c.main, "/radyo1/canli", audio.MP3, 1)
	first := listen(t, c.main, "/radyo1/canli", audio.MP3, false)
	dead := c.edgeOf(first.resp.Request.URL.String())
	c.edges[dead].Close()
	start := time.Now()
	select {
	case <-first.done:
	case <-time.After(5 * time.Second):
		t.Fatal("listener still connected")
	}
	var again *player
	waitFor(t, "connection to the other edge", func() bool {
		p, err := tryListen(t, c.main, "/radyo1/canli", audio.MP3, false)
		again = p
		return err == nil // an error means that the main server has not noticed the failure yet
	})
	t.Logf("back on the air after %v", time.Since(start).Round(10*time.Millisecond))
	time.Sleep(time.Second)
	again.check(t)

	// Without any edge the main server takes over itself.
	c.edges[1-dead].Close()
	waitFor(t, "main server serves", func() bool {
		r, err := http.Get("http://" + c.main.Addr() + "/radyo1/canli")
		if err == nil {
			r.Body.Close()
		}
		return err == nil && r.StatusCode == 200 && strings.HasPrefix(r.Request.URL.String(), "http://"+c.main.Addr())
	})
	b.stop()
}

func TestClusterHLS(t *testing.T) {
	t.Parallel()
	c := startCluster(t, 2, func(s *config.Snapshot) {
		s.Stations[0].Renditions = []int{48}
		s.Stations[0].Mounts[0].GiveUp = 60 // on a busy computer the test can take longer than the usual second
	})
	fillHLS(t, c.main, "/radyo1/canli", audio.AAC, 40)
	base := "http://" + c.main.Addr()
	s, master, _ := get(t, base+"/radyo1/canli/hls.m3u8")
	v := regexp.MustCompile(`(?m)^http.*$`).FindAllString(master, -1)
	if s != 200 || len(v) != 2 || c.edgeOf(v[0]) == c.edgeOf(v[1]) {
		t.Fatal(s, master)
	}
	media := func(u string) string {
		s, list, _ := get(t, u)
		if s != 200 {
			t.Fatal(u, s, list)
		}
		return list
	}
	_, local, _ := get(t, base+"/radyo1/canli/hls/"+v[0][strings.Index(v[0], "media.m3u8"):])
	a, b := media(v[0]), media(v[1])
	if a != b || a != local {
		t.Fatalf("servers offer different playlists\n%s\n%s\n%s", a, b, local)
	}
	for _, seg := range regexp.MustCompile(`(?m)^\d+\.aac.*$`).FindAllString(a, -1) {
		var bodies []string
		for _, u := range []string{v[0], v[1], base + "/radyo1/canli/hls/x"} {
			s, body, _ := get(t, u[:strings.LastIndex(u, "/")+1]+seg)
			if s != 200 {
				t.Fatal(s, u, seg, body)
			}
			bodies = append(bodies, body)
		}
		if bodies[0] != bodies[1] || bodies[0] != bodies[2] {
			t.Fatal("servers offer different segments", seg)
		}
	}
	// Live segments after the history must be the same as well.
	m := c.main.lookup("/radyo1/canli")
	src := m.Source()
	ch := newSynth(5000)
	for range 14 * 2 {
		x := ch.chunk()
		if !m.Push(src, x) {
			t.Fatal("push")
		}
	}
	waitFor(t, "same playlists after live audio", func() bool {
		_, l, _ := get(t, base+"/radyo1/canli/hls/"+v[0][strings.Index(v[0], "media.m3u8"):])
		return l != local && media(v[0]) == l && media(v[1]) == l
	})
	_, list, _ := get(t, v[1])
	seg := regexp.MustCompile(`(?m)^\d+\.aac.*$`).FindAllString(list, -1)
	_, x, _ := get(t, v[0][:strings.LastIndex(v[0], "/")+1]+seg[len(seg)-1])
	_, y, _ := get(t, base+"/radyo1/canli/hls/"+seg[len(seg)-1])
	if x != y || len(x) < 50000 {
		t.Fatal("live segments differ")
	}
}

func TestClusterAuthorization(t *testing.T) {
	t.Parallel()
	c := startCluster(t, 1, nil)
	edge := c.edges[0]
	call := func(e *Engine, token, method, path string, body string) int {
		t.Helper()
		p := cluster.Peer{Address: e.clusterAddrs[0].String(), Fingerprint: e.identity.Fingerprint, Token: token}
		req, _ := http.NewRequest(method, "https://x"+path, strings.NewReader(body))
		r, err := p.Client(5 * time.Second).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		r.Body.Close()
		return r.StatusCode
	}
	arch := cluster.ArchiveToken(edge.controlToken)
	for _, x := range []struct {
		e            *Engine
		token        string
		method, path string
		want         int
	}{
		{edge, "", "GET", "/v1/status", 401},
		{edge, "x", "PUT", "/v1/config", 401},
		{edge, c.token[0], "PUT", "/v1/config", 401}, // the token for relaying does not control
		{edge, edge.controlToken, "GET", "/v1/status", 200},
		{edge, edge.controlToken, "PUT", "/v1/geo/x.mmdb", 404},
		{edge, edge.controlToken, "PUT", "/v1/geo/GeoLite2-City.mmdb", 400},
		{edge, arch, "GET", "/v1/spool/access", 200},
		{edge, arch, "GET", "/v1/spool/stats", 401},
		{edge, arch, "GET", "/v1/listeners", 401},
		{edge, arch, "POST", "/v1/spool/access/ack?consumer=panel", 401},
		{c.main, "", "GET", "/v1/status", 401}, // nothing controls the main server from outside
		{c.main, c.token[0], "GET", "/v1/status", 401},
		{c.main, c.token[0], "PUT", "/v1/config", 401},
		{c.main, c.token[0], "GET", "/v1/spool/access", 401},
		{c.main, c.token[0], "GET", "/v1/relay/radyo1/canli", 404}, // offline
		{c.main, cluster.NewToken(), "GET", "/v1/relay/radyo1/canli", 401},
		{c.main, "", "POST", "/v1/edge/report", 401},
	} {
		if got := call(x.e, x.token, x.method, x.path, "{"); got != x.want {
			t.Errorf("%s %s: %d instead of %d", x.method, x.path, got, x.want)
		}
	}
	// Another certificate at the same address is refused.
	p := cluster.Peer{Address: edge.clusterAddrs[0].String(), Fingerprint: c.main.identity.Fingerprint, Token: edge.controlToken}
	if _, err := p.Client(5 * time.Second).Get("https://x/v1/status"); err == nil || !strings.Contains(err.Error(), "certificate") {
		t.Error("wrong certificate accepted", err)
	}
	if _, err := tls.Dial("tcp", c.main.clusterAddrs[0].String(), &tls.Config{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12}); err == nil {
		t.Error("old TLS version accepted")
	}
	// Removing the edge ends its access at once and leaves the listeners here.
	s := baseSnapshot()
	if err := c.main.Apply(s); err != nil {
		t.Fatal(err)
	}
	if got := call(c.main, c.token[0], "GET", "/v1/relay/radyo1/canli", ""); got != 401 {
		t.Error("removed edge still has access", got)
	}
	// The join code carries everything the panel needs.
	edge.cfg.ClusterAddress = "kenar1.example.com:8444"
	code, err := JoinCode(edge.cfg)
	if err != nil {
		t.Fatal(err)
	}
	j, err := cluster.ParseCode(" " + code[:40] + "\n" + code[40:])
	if err != nil || j.Token != edge.controlToken || j.Fingerprint != edge.identity.Fingerprint || j.ID != "kenar1" {
		t.Fatal(err, j.ID)
	}
	if _, err := cluster.ParseCode(code[:len(code)-9]); err == nil {
		t.Error("cut join code accepted")
	}
}

func TestClusterLimitsAndPause(t *testing.T) {
	t.Parallel()
	c := startCluster(t, 2, func(s *config.Snapshot) {
		s.Stations[0].MaxListeners = 3
		s.Cluster.Edges[1].Paused = true
	})
	broadcast(t, c.main, "/radyo1/canli", audio.MP3, 1)
	var ps []*player
	for range 3 {
		p := listen(t, c.main, "/radyo1/canli", audio.MP3, false)
		ps = append(ps, p)
		if c.edgeOf(p.resp.Request.URL.String()) != 0 {
			t.Fatal("a paused edge got a listener")
		}
	}
	waitFor(t, "count", func() bool { return c.main.lookup("/radyo1/canli").totalListeners() == 3 })
	waitFor(t, "limit on the other edge", func() bool { // for those who go there directly
		p, err := tryListen(t, c.edges[1], "/radyo1/canli", audio.MP3, false)
		if err == nil {
			p.resp.Body.Close()
		}
		return err != nil
	})
	waitFor(t, "count", func() bool { return c.main.lookup("/radyo1/canli").totalListeners() == 3 })
	if s, b, _ := get(t, "http://"+c.main.Addr()+"/radyo1/canli"); s != 503 || !strings.Contains(b, "full") {
		t.Fatal("limit of the station ignored", s, b)
	}
	// Without listeners the edge gives the stream back.
	m := c.edges[0].lookup("/radyo1/canli")
	c.main.Apply(baseSnapshot()) // a removed edge is cut off, too
	waitFor(t, "relay refused", func() bool { return m.Program() == nil || m.State().String() == "hold" })
	c.main.Apply(c.snap)
	waitFor(t, "edge online again", func() bool { return c.main.edgeStatus()[0].Online })
	ps[0].resp.Body.Close()
	// The other edge may have reported the listener that has just left; numbers are exchanged once a second.
	waitFor(t, "room", func() bool { return m.station.listeners.Load() == 2 && m.station.elsewhere.Load() == 0 })
	for _, p := range append(ps, listen(t, c.edges[0], "/radyo1/canli", audio.MP3, false)) {
		p.resp.Body.Close()
	}
	waitFor(t, "listeners gone", func() bool { return m.listenerCount() == 0 })
	m.pull.touched.Store(0)
	waitFor(t, "relay stopped", func() bool { return m.Program() == nil && m.Source() == nil })
	var st struct {
		Edges []edgeStatus `json:"edges"`
	}
	_, b, _ := get(t, "http://"+c.main.InternalAddr()+"/v1/status")
	if err := json.NewDecoder(bytes.NewReader([]byte(b))).Decode(&st); err != nil || len(st.Edges) != 2 || !st.Edges[0].Online {
		t.Fatal(err, b)
	}
}

func TestClusterMainRestart(t *testing.T) {
	t.Parallel()
	c := startCluster(t, 1, nil)
	b := broadcast(t, c.main, "/radyo1/canli", audio.MP3, 1)
	p := listen(t, c.main, "/radyo1/canli", audio.MP3, false)
	waitFor(t, "audio", func() bool { return p.heard(1) })
	waitFor(t, "count", func() bool { return c.main.lookup("/radyo1/canli").totalListeners() == 1 })

	// The main server starts again under the same address and with the same key.
	b.stop()
	c.cable[0].plug(false)
	c.main.Close()
	main := startEngine(t, c.snap, func(e *config.Engine) {
		e.DataDir, e.ClusterListen = c.main.cfg.DataDir, []string{"127.0.0.1:0"}
	})
	c.cable[0].mu.Lock()
	c.cable[0].to = main.ClusterAddr()
	c.cable[0].mu.Unlock()
	c.cable[0].plug(true)
	waitFor(t, "edge in touch", func() bool { return main.edgeStatus()[0].Online })
	time.Sleep(time.Second) // the edge asks while there is no source yet
	broadcast(t, main, "/radyo1/canli", audio.MP3, 2)
	waitFor(t, "the same connection plays on", func() bool { return p.heard(2) })
	m := main.lookup("/radyo1/canli")
	waitFor(t, "listeners counted", func() bool { return m.totalListeners() == 1 })
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.joined != 0 {
		t.Fatal("listeners from before count as new", m.joined)
	}
}
