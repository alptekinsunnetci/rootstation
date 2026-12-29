package engine

import (
	"crypto/rand"
	"crypto/tls"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/cluster"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/geo"
)

// edges is what the main server knows about its edge servers.
type edges struct {
	mu   sync.Mutex
	byID map[string]*edgeState
}

type edgeState struct {
	seen     time.Time
	report   edgeReport
	assigned int64 // listeners sent there since the last report
}

func (e *Engine) loadCluster() (err error) {
	e.edges.byID = map[string]*edgeState{}
	if e.identity, err = cluster.LoadIdentity(filepath.Join(e.cfg.DataDir, "cluster.pem")); err != nil {
		return err
	}
	if e.cfg.Edge {
		e.controlToken, err = cluster.LoadToken(filepath.Join(e.cfg.DataDir, "cluster.token"))
	}
	return err
}

// JoinCode is what the administrator enters in the panel to add this edge.
func JoinCode(cfg *config.Engine) (string, error) {
	if !cfg.Edge {
		return "", errors.New("this is not an edge server")
	}
	if !cluster.ValidAddress(cfg.ClusterAddress) {
		return "", errors.New("cluster_address (CLUSTER_ADDRESS) is not set")
	}
	id, err := cluster.LoadIdentity(filepath.Join(cfg.DataDir, "cluster.pem"))
	if err != nil {
		return "", err
	}
	t, err := cluster.LoadToken(filepath.Join(cfg.DataDir, "cluster.token"))
	if err != nil {
		return "", err
	}
	return cluster.Join{ID: cfg.ServerID, Peer: cluster.Peer{Address: cfg.ClusterAddress, Fingerprint: id.Fingerprint, Token: t}}.Code(), nil
}

// applyCluster is called with applyMu held, after the snapshot was stored.
func (e *Engine) applyCluster(s *config.Snapshot) {
	if k, err := hex.DecodeString(s.Cluster.HLSKey); err == nil && len(k) == 32 {
		e.hls.key.Store(&k)
	} else {
		e.hls.key.Store(&e.hls.ownKey)
	}
	if e.cfg.Edge {
		e.setOrigin(s.Cluster.Origin)
	}
	if e.running && (e.cfg.Edge || len(s.Cluster.Edges) > 0) {
		e.openCluster()
	}
}

// openCluster listens for the panel and other engines. A single server never
// opens this port.
func (e *Engine) openCluster() {
	if e.clusterOpen {
		return
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{e.identity.Cert}}
	for _, addr := range e.cfg.ClusterListen {
		ln, err := net.Listen("tcp", addr)
		if err != nil {
			slog.Error("cluster port not available", "addr", addr, "err", err)
			continue
		}
		e.clusterOpen = true
		e.clusterAddrs = append(e.clusterAddrs, ln.Addr())
		slog.Info("cluster port open", "addr", ln.Addr().String())
		e.serve(&listener{Listener: ln, tls: tc, max: 4000, open: &e.metrics.clusterConns, refused: &e.metrics.refused,
			perIP: 1000, ips: &e.metrics.clusterAddresses}, e.clusterHandler())
	}
}

func (e *Engine) clusterHandler() http.Handler {
	full := http.NewServeMux()
	full.Handle("/", e.internalHandler(true))
	full.HandleFunc("PUT /v1/geo/{file}", e.putGeo)
	full.HandleFunc("DELETE /v1/geo/{file}", e.deleteGeo)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/relay/{station}/{mount}", func(w http.ResponseWriter, r *http.Request) {
		id, ok := e.edgeAuth(w, r)
		if ok {
			http.NewResponseController(w).SetReadDeadline(time.Time{}) // sets its own limits
			t := cluster.Bearer(r)
			e.serveRelay(w, r, func() bool { return e.edgeByToken(t) == id })
		}
	})
	mux.HandleFunc("/v1/video/", e.serveEdgeVideo)
	mux.HandleFunc("POST /v1/edge/report", func(w http.ResponseWriter, r *http.Request) {
		id, ok := e.edgeAuth(w, r)
		if !ok {
			return
		}
		var rep edgeReport
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8<<20)).Decode(&rep); err != nil {
			http.Error(w, "bad report", http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, e.edgeReported(id, rep))
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t := cluster.Bearer(r)
		switch {
		case e.controlToken == "":
		case cluster.Match(t, cluster.TokenHash(e.controlToken)):
			setTimes(w, 5*time.Minute)
			full.ServeHTTP(w, r)
			return
		case cluster.Match(t, cluster.TokenHash(cluster.ArchiveToken(e.controlToken))) &&
			(r.Method == "GET" && r.URL.Path == "/v1/spool/access" ||
				r.Method == "POST" && r.URL.Path == "/v1/spool/access/ack" && r.URL.Query().Get("consumer") == ConsumerArchive):
			setTimes(w, 5*time.Minute)
			full.ServeHTTP(w, r)
			return
		}
		http.Error(w, "not allowed", http.StatusUnauthorized)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setTimes(w, 15*time.Second) // until the caller has proved who it is
		mux.ServeHTTP(w, r)
	})
}

func (e *Engine) edgeByToken(token string) string {
	for _, x := range e.snap.Load().Cluster.Edges {
		if cluster.Match(token, x.TokenHash) {
			return x.ID
		}
	}
	return ""
}

func (e *Engine) edgeAuth(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := e.edgeByToken(cluster.Bearer(r))
	if id == "" {
		http.Error(w, "not allowed", http.StatusUnauthorized)
	}
	return id, id != ""
}

func (e *Engine) putGeo(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("file")
	if name != geo.CityFile && name != geo.ASNFile {
		http.Error(w, "unknown file", http.StatusNotFound)
		return
	}
	err := os.MkdirAll(e.cfg.GeoDir, 0o750)
	path := filepath.Join(e.cfg.GeoDir, name)
	tmp := path + ".new"
	defer os.Remove(tmp)
	var f *os.File
	if err == nil {
		f, err = os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
	}
	if err == nil {
		setTimes(w, 10*time.Minute)
		_, err = io.Copy(f, http.MaxBytesReader(w, r.Body, 1<<30))
		err = errors.Join(err, f.Close())
	}
	if err == nil {
		err = geo.Check(tmp)
	}
	if err == nil {
		err = os.Rename(tmp, path)
		e.geo.Reload()
	}
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (e *Engine) deleteGeo(w http.ResponseWriter, r *http.Request) {
	if name := r.PathValue("file"); name == geo.CityFile || name == geo.ASNFile {
		os.Remove(filepath.Join(e.cfg.GeoDir, name))
		e.geo.Reload()
	}
	w.WriteHeader(http.StatusNoContent)
}

// edgeAnswer tells an edge how many listeners the other servers have, so that
// it can apply the limits of stations and mounts to all of them together.
type edgeAnswer struct {
	Stations map[string]int64 `json:"stations,omitempty"`
	Mounts   map[string]int   `json:"mounts,omitempty"` // by path
}

// edgeReported takes over the listener numbers of an edge.
func (e *Engine) edgeReported(id string, rep edgeReport) edgeAnswer {
	left := 1_000_000
	for _, x := range e.snap.Load().Cluster.Edges {
		if x.ID == id && x.MaxListeners > 0 {
			left = x.MaxListeners
		}
	}
	rep.Viewers = min(max(rep.Viewers, 0), 1_000_000)
	for i := range rep.Mounts { // a broken edge must not close the stations everywhere
		x := &rep.Mounts[i]
		x.Now = min(max(x.Now, 0), left)
		left -= x.Now
		x.HLS = min(max(x.HLS, 0), x.Now)
	}
	e.edges.mu.Lock()
	defer e.edges.mu.Unlock()
	st := e.edges.byID[id]
	if st == nil {
		st = &edgeState{}
		e.edges.byID[id] = st
		slog.Info("edge server connected", "edge", id, "version", rep.Version)
	} else if time.Since(st.seen) > reportValid {
		slog.Info("edge server is back", "edge", id)
	}
	old := map[[2]string]edgeMount{}
	if st.report.Started.Equal(rep.Started) {
		for _, x := range st.report.Mounts {
			old[[2]string{x.Station, x.Mount}] = x
		}
	} else if st.seen.IsZero() { // this server has started again; what the edge counted before is no news
		for _, x := range rep.Mounts {
			old[[2]string{x.Station, x.Mount}] = x
		}
	}
	for _, x := range rep.Mounts {
		if m := e.lookup("/" + x.Station + "/" + x.Mount); m != nil {
			o := old[[2]string{x.Station, x.Mount}]
			m.mu.Lock()
			m.joined += max(x.Joined-o.Joined, 0)
			m.left += max(x.Left-o.Left, 0)
			m.mu.Unlock()
		}
	}
	st.seen, st.report, st.assigned = time.Now(), rep, 0
	if rep.Stopping {
		slog.Info("edge server is stopping", "edge", id)
		st.seen = time.Now().Add(-2 * reportValid)
	}
	e.countEdges()

	own := map[string]int64{}
	ans := edgeAnswer{Stations: map[string]int64{}, Mounts: map[string]int{}}
	here := map[[2]string]int{}
	if !rep.Stopping {
		for _, x := range rep.Mounts {
			own[x.Station] += int64(x.Now)
			here[[2]string{x.Station, x.Mount}] = x.Now
		}
	}
	for _, m := range *e.order.Load() {
		sc := m.station.cfg.Load()
		if sc.MaxListeners > 0 {
			if n := m.station.listeners.Load() + m.station.remote.Load() - own[m.station.id]; n > 0 {
				ans.Stations[m.station.id] = n
			}
		}
		if m.cfg.Load().MaxListeners > 0 {
			if n := m.totalListeners() - here[[2]string{m.station.id, m.name}]; n > 0 {
				ans.Mounts[m.path()] = n
			}
		}
	}
	return ans
}

// setElsewhere takes over the answer of the main server.
func (e *Engine) setElsewhere(a edgeAnswer) {
	for _, m := range *e.order.Load() {
		m.station.elsewhere.Store(a.Stations[m.station.id])
		m.mu.Lock()
		m.elsewhere = a.Mounts[m.path()]
		m.mu.Unlock()
	}
}

// countEdges adds up the listeners on all edges that are in touch. It is
// called with the edges locked.
func (e *Engine) countEdges() {
	sum := map[*mount]edgeMount{}
	total := map[*station]int64{}
	for _, x := range e.snap.Load().Cluster.Edges {
		st := e.edges.byID[x.ID]
		if st == nil || time.Since(st.seen) > reportValid {
			continue
		}
		for _, r := range st.report.Mounts {
			if m := e.lookup("/" + r.Station + "/" + r.Mount); m != nil {
				s := sum[m]
				s.Now += r.Now
				s.HLS += r.HLS
				sum[m] = s
				total[m.station] += int64(r.Now)
			}
		}
	}
	for _, m := range *e.order.Load() {
		m.mu.Lock()
		m.remote, m.remoteHLS = sum[m].Now, sum[m].HLS
		m.peakAll = max(m.peakAll, len(m.listeners)+m.hlsListeners+m.remote)
		m.mu.Unlock()
		m.station.remote.Store(total[m.station])
	}
}

// watchEdges notices edges that have gone silent.
func (e *Engine) watchEdges() {
	if len(e.snap.Load().Cluster.Edges) == 0 {
		return
	}
	e.edges.mu.Lock()
	defer e.edges.mu.Unlock()
	for id, st := range e.edges.byID {
		if d := time.Since(st.seen); d > reportValid && d < reportValid+1100*time.Millisecond {
			slog.Error("edge server does not answer, its listeners go to other servers", "edge", id)
		}
	}
	e.countEdges()
}

// target is a server that can take a listener. An empty URL is this one.
type target struct {
	id, url string
	load    float64
	video   bool // it can pass on video
	mbps    int64
}

// targets lists the servers for a new listener, the best one first. An empty
// result means that this server has to serve the listener itself.
func (e *Engine) targets() (list []target) {
	c := e.snap.Load().Cluster
	if e.cfg.Edge || len(c.Edges) == 0 {
		return nil
	}
	// Servers without a limit count as if they had room for 10,000.
	load := func(n int64, limit int) float64 {
		if limit <= 0 {
			limit = 10000
		}
		return float64(n) / float64(limit)
	}
	e.edges.mu.Lock()
	defer e.edges.mu.Unlock()
	for _, x := range c.Edges {
		st := e.edges.byID[x.ID]
		if x.Paused || st == nil || time.Since(st.seen) > reportValid {
			continue
		}
		n := st.report.Listeners + st.report.Viewers + st.assigned
		if x.MaxListeners > 0 && n >= int64(x.MaxListeners) {
			continue
		}
		list = append(list, target{x.ID, x.URL, load(n, x.MaxListeners), st.report.Video, st.report.VideoMbps})
	}
	if limit := e.snap.Load().Limits.MaxListeners; len(list) > 0 && c.MainServes && (limit <= 0 || e.metrics.listeners.Load() < int64(limit)) {
		list = append(list, target{load: load(e.metrics.listeners.Load(), limit)})
	}
	if len(list) > 1 { // equal servers take turns
		n, _ := rand.Int(rand.Reader, big.NewInt(int64(len(list))))
		k := int(n.Int64())
		list = append(list[k:], list[:k]...)
	}
	slices.SortStableFunc(list, func(a, b target) int {
		switch {
		case a.load < b.load:
			return -1
		case a.load > b.load:
			return 1
		}
		return 0
	})
	return list
}

func (e *Engine) assigned(id string) {
	e.edges.mu.Lock()
	defer e.edges.mu.Unlock()
	if st := e.edges.byID[id]; st != nil {
		st.assigned++
	}
}

// redirect sends a listener to an edge server. It reports false when this
// server should answer.
func (e *Engine) redirect(w *recorder, r *http.Request, m *mount) bool {
	list := e.targets()
	if len(list) == 0 || list[0].url == "" {
		return false
	}
	if err := e.checkTotals(m); err != nil {
		e.metrics.rejected.Add(1)
		w.Header().Set("Retry-After", "30")
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return true
	}
	e.assigned(list[0].id)
	e.metrics.redirected.Add(1)
	w.Header().Set("Cache-Control", "no-store")
	to := list[0].url + m.path()
	if r.URL.RawQuery != "" {
		to += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, to, http.StatusFound)
	return true
}

// checkTotals applies the limits of station and mount to all servers together.
// The numbers of the edges are up to a second old.
func (e *Engine) checkTotals(m *mount) error {
	sc, mc := m.station.cfg.Load(), m.cfg.Load()
	switch {
	case sc.NoNewListeners:
		return errors.New("traffic quota is used up")
	case sc.MaxListeners > 0 && m.station.listeners.Load()+m.station.remote.Load() >= int64(sc.MaxListeners):
		return errors.New("station is full")
	case mc.MaxListeners > 0 && m.totalListeners() >= mc.MaxListeners:
		return errors.New("mount is full")
	}
	return nil
}

// totalListeners includes those on other servers.
func (m *mount) totalListeners() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.listeners) + m.hlsListeners + m.remote + m.elsewhere
}

type edgeStatus struct {
	ID        string    `json:"id"`
	Online    bool      `json:"online"`
	Seen      time.Time `json:"seen,omitzero"`
	Listeners int64     `json:"listeners"`
	Viewers   int64     `json:"viewers"`
}

func (e *Engine) edgeStatus() []edgeStatus {
	out := []edgeStatus{}
	e.edges.mu.Lock()
	defer e.edges.mu.Unlock()
	for _, x := range e.snap.Load().Cluster.Edges {
		s := edgeStatus{ID: x.ID}
		if st := e.edges.byID[x.ID]; st != nil {
			s.Seen, s.Online, s.Listeners, s.Viewers = st.seen, time.Since(st.seen) <= reportValid, st.report.Listeners, st.report.Viewers
		}
		out = append(out, s)
	}
	return out
}
