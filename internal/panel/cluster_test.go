package panel

import (
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/maxmind/mmdbwriter/mmdbtype"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/engine"
	"rootstation.com/broadcast-server/internal/geo"
)

func (e *env) newEdge(id string) (*engine.Engine, string) {
	e.t.Helper()
	// The address must be known before the start. Ports that the system gives
	// to anybody could go to another test in the meantime, so take one below them.
	var ln net.Listener
	var err error
	for range 50 {
		if ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", 20_000+rand.IntN(10_000))); err == nil {
			break
		}
	}
	if err != nil {
		e.t.Fatal(err)
	}
	addr := ln.Addr().String()
	ln.Close()
	cfg := &config.Engine{ServerID: id, Edge: true, Listen: []string{"127.0.0.1:0"}, ClusterListen: []string{addr}, ClusterAddress: addr, DataDir: filepath.Join(e.dir, id)}
	if err := cfg.SetDefaults("/"); err != nil {
		e.t.Fatal(err)
	}
	x, err := engine.New(cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	if err := x.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(x.Close)
	code, err := engine.JoinCode(cfg)
	if err != nil {
		e.t.Fatal(err)
	}
	return x, code
}

func TestClusterFromPanel(t *testing.T) {
	t.Parallel()
	e := newEnv(t, func(media string) {
		os.MkdirAll(filepath.Join(media, "geo"), 0o750)
		os.WriteFile(filepath.Join(media, "geo", geo.CityFile), geoDB(t, "GeoLite2-City", mmdbtype.Map{"country": mmdbtype.Map{"iso_code": mmdbtype.String("TR")}}), 0o640)
	})
	e.withStats()
	a := e.setup()
	var made struct {
		Password string `json:"source_password"`
	}
	a.do("POST", "/stations", m{"id": "r"}, 201, &made)

	x, code := e.newEdge("kenar1")
	if b := a.do("POST", "/servers", m{"code": code, "public_url": "http://" + x.Addr()}, 400, nil); !strings.Contains(b, "main_address") {
		t.Fatal(b)
	}
	a.do("PUT", "/servers/main", m{"address": "yok"}, 400, nil)
	a.do("PUT", "/servers/main", m{"address": "127.0.0.1:1"}, 204, nil)
	a.do("POST", "/servers", m{"code": code[:50], "public_url": "http://" + x.Addr()}, 400, nil)
	a.do("POST", "/servers", m{"code": code, "public_url": "http://" + x.Addr() + "/x"}, 400, nil)
	a.do("POST", "/servers", m{"code": code, "public_url": "http://" + x.Addr(), "name": "Kenar"}, 201, nil)
	a.do("POST", "/servers", m{"code": code, "public_url": "http://" + x.Addr()}, 409, nil)
	e.eventually("cluster port of the main server", func() bool { return e.engine.ClusterAddr() != "" })
	a.do("PUT", "/servers/main", m{"address": e.engine.ClusterAddr()}, 204, nil)

	var secret string
	if err := e.panel.db.QueryRow(t.Context(), `SELECT control_token || relay_token || hls_key FROM servers WHERE edge`).Scan(&secret); err != nil || strings.Contains(code, secret[:20]) {
		t.Fatal("tokens must be stored encrypted", err)
	}
	if b, _ := os.ReadFile(filepath.Join(e.dir, "kenar1", "stations.json")); strings.Contains(string(b), "argon2") {
		t.Fatal("source passwords do not belong on an edge")
	}

	src, err := net.Dial("tcp", e.engine.Addr())
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	e.eventually("station known", func() bool {
		r, err := http.Get("http://" + e.engine.Addr() + "/r/nowplaying.json")
		return err == nil && r.StatusCode == 200
	})
	req, _ := http.NewRequest("PUT", "/", nil)
	req.SetBasicAuth("source", made.Password)
	io.WriteString(src, "SOURCE /r/canli ICE/1.0\r\nAuthorization: "+req.Header.Get("Authorization")+"\r\nContent-Type: audio/mpeg\r\n\r\n")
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
	var resp *http.Response
	e.eventually("redirect to the edge", func() bool {
		r, err := http.Get("http://" + e.engine.Addr() + "/r/canli")
		if err != nil {
			return false
		}
		if r.StatusCode != 200 || r.Request.URL.Host != x.Addr() {
			r.Body.Close()
			return false
		}
		resp = r
		return true
	})
	go io.Copy(io.Discard, resp.Body)

	type view struct {
		ID        string `json:"id"`
		Online    bool   `json:"online"`
		Listeners int    `json:"listeners"`
		Error     string `json:"error"`
	}
	var servers []view
	e.eventually("the panel sees the listener", func() bool {
		a.do("GET", "/servers", nil, 200, &servers)
		var s station
		a.do("GET", "/stations/r", nil, 200, &s)
		return len(servers) == 2 && servers[1].Online && servers[1].Listeners == 1 && s.Mounts[0].Live != nil && s.Mounts[0].Live.Listeners == 1
	})
	var list []engineListener
	a.do("GET", "/stations/r/listeners?ip=1", nil, 200, &list)
	if len(list) != 1 || list[0].Server != "kenar1" || list[0].IP != "127.0.0.1" {
		t.Fatalf("%+v", list)
	}
	for _, path := range []string{"/report/now", "/stations/r/report/now"} {
		var now nowReport
		if a.do("GET", path, nil, 200, &now); now.Listeners != 1 || len(now.Countries) != 1 || now.Countries[0].Listeners != 1 || len(now.Cities) != 1 {
			t.Fatalf("%s: %+v", path, now)
		}
	}
	e.eventually("location database on the edge", func() bool {
		for _, x := range e.panel.edgeList() {
			if st := x.status(); st != nil && !st.GeoBuilt[geo.CityFile].IsZero() {
				return true
			}
		}
		return false
	})
	a.do("DELETE", "/stations/r/listeners/"+list[0].ID, nil, 204, nil)
	e.eventually("listener gone", func() bool { return e.panel.edgeListeners() == 0 })

	// Statistics and traffic of the edge arrive under the station.
	time.Sleep(700 * time.Millisecond)
	for _, ed := range e.panel.edgeList() {
		for _, n := range []string{"stats", "access"} {
			if err := e.panel.drain(t.Context(), ed.client, ed.ID, n); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := e.count(`SELECT count() AS n FROM sessions WHERE station = 'r' AND server_id = 'kenar1' AND reason = 'kicked'`); n != 1 {
		t.Fatal("sessions from the edge", n)
	}
	if n := e.count(`SELECT count() AS n FROM access_log WHERE server_id = 'kenar1' AND service = 'icecast'`); n != 1 {
		t.Fatal("access records from the edge", n)
	}
	st := &engineStatus{Started: time.Now(), Mounts: []engineMount{{Station: "r", Mount: "canli", BytesOut: 1000}}}
	for _, id := range []string{"kenar1", "kenar1", "kenar2"} {
		if err := e.panel.recordLive(t.Context(), id, st); err != nil {
			t.Fatal(err)
		}
	}
	var bytes, counters int64
	e.panel.db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM traffic_counters WHERE edge LIKE 'kenar%'), (SELECT bytes FROM traffic_monthly)`).Scan(&counters, &bytes)
	if counters != 2 || bytes < 2000 {
		t.Fatal("traffic of two servers", counters, bytes)
	}

	// Removal in order: pause, wait, remove.
	if b := a.do("DELETE", "/servers/kenar1", nil, 409, nil); !strings.Contains(b, "not_drained") {
		t.Fatal(b)
	}
	a.do("PUT", "/servers/kenar1", m{"public_url": "http://" + x.Addr(), "paused": true}, 204, nil)
	// Records the 5651 archive has not read yet are not given up silently.
	a.do("PUT", "/settings/law5651", m{"value": m{"enabled": true}, "reason": "deneme"}, 204, nil)
	e.eventually("server paused", func() bool {
		l := e.panel.edgeList()
		return len(l) == 1 && l[0].Paused && l[0].status() != nil && l[0].status().Listeners == 0
	})
	if b := a.do("DELETE", "/servers/kenar1", nil, 409, nil); !strings.Contains(b, "not_collected") {
		t.Fatal(b)
	}
	a.do("PUT", "/settings/law5651", m{"value": m{"enabled": false}, "reason": "deneme"}, 204, nil)
	e.eventually("removed", func() bool {
		req, _ := http.NewRequest("DELETE", e.url+"/api/v1/servers/kenar1", nil)
		req.Header.Set("X-Requested-With", "rsbs")
		r, err := a.http.Do(req)
		return err == nil && r.StatusCode == 204
	})
	e.eventually("main server serves again", func() bool {
		r, err := http.Get("http://" + e.engine.Addr() + "/r/canli")
		if err != nil {
			return false
		}
		r.Body.Close()
		return r.StatusCode == 200 && r.Request.URL.Host == e.engine.Addr()
	})
	if b := a.do("GET", "/audit", nil, 200, nil); !strings.Contains(b, "server_added") || !strings.Contains(b, "server_removed") || strings.Contains(b, code) {
		t.Fatal(b)
	}
}
