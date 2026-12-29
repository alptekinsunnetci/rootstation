package panel

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"rootstation.com/broadcast-server/internal/cluster"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/geo"
)

// A cluster has one main server, which receives the streams and runs this
// panel, and edge servers, which pass the streams on to listeners. The panel
// controls each edge over a pinned TLS connection.

type server struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Edge         bool   `json:"edge"`
	Address      string `json:"address"`
	PublicURL    string `json:"public_url"`
	MaxListeners int    `json:"max_listeners"`
	Paused       bool   `json:"paused"`
	MainServes   bool   `json:"main_serves"`

	fingerprint, control, relay, hlsKey string
}

func (s *Server) loadServers(ctx context.Context, q querier) (main *server, edges []*server, err error) {
	rows, err := q.Query(ctx, `SELECT id, name, edge, address, public_url, max_listeners, paused, main_serves, fingerprint, control_token, relay_token, hls_key
		FROM servers WHERE edge OR id = $1 ORDER BY id`, s.cfg.ServerID)
	if err != nil {
		return nil, nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*server, error) {
		x := &server{}
		err := r.Scan(&x.ID, &x.Name, &x.Edge, &x.Address, &x.PublicURL, &x.MaxListeners, &x.Paused, &x.MainServes, &x.fingerprint, &x.control, &x.relay, &x.hlsKey)
		for _, p := range []*string{&x.control, &x.relay, &x.hlsKey} {
			var oerr error
			*p, oerr = s.box.open(*p)
			err = errors.Join(err, oerr)
		}
		return x, err
	})
	for _, x := range list {
		if x.Edge {
			edges = append(edges, x)
		} else {
			main = x
		}
	}
	if err == nil && main == nil {
		err = errors.New("the main server is not in the database")
	}
	return main, edges, err
}

// addCluster completes the configuration of the main server.
func (s *Server) addCluster(ctx context.Context, q querier, snap *config.Snapshot) error {
	main, list, err := s.loadServers(ctx, q)
	if err != nil || len(list) == 0 {
		return err
	}
	snap.Cluster = config.Cluster{HLSKey: main.hlsKey, MainServes: main.MainServes}
	for _, x := range list {
		snap.Cluster.Edges = append(snap.Cluster.Edges, config.Edge{ID: x.ID, URL: x.PublicURL, TokenHash: cluster.TokenHash(x.relay), MaxListeners: x.MaxListeners, Paused: x.Paused})
	}
	return nil
}

// edgeSnapshot is what one edge needs to know. It gets no source passwords
// and nothing about other edges.
func edgeSnapshot(main *config.Snapshot, x *server, origin cluster.Peer, video bool) *config.Snapshot {
	s := *engineSnapshot(main, video)
	s.Cluster = config.Cluster{HLSKey: main.Cluster.HLSKey, Origin: &origin}
	s.Limits.MaxListeners = x.MaxListeners
	s.TLS = config.TLS{Email: main.TLS.Email, PlainListeners: main.TLS.PlainListeners}
	if u, err := url.Parse(x.PublicURL); err == nil && u.Scheme == "https" {
		s.TLS.StreamDomain = u.Hostname()
	}
	s.Directory, s.HomePage = false, ""
	for i := range s.Stations {
		st := &s.Stations[i]
		st.SourcePasswordHash, st.Player.Logo, st.Page = "", "", config.Page{}
		st.Mounts = slices.Clone(st.Mounts)
		for j := range st.Mounts {
			st.Mounts[j].FallbackMount, st.Mounts[j].FallbackFile = "", ""
		}
	}
	return &s
}

func mainAddress(main *server, set *settings) string {
	if main.Address == "" && set.TLS.StreamDomain != "" {
		return set.TLS.StreamDomain + ":" + cluster.DefaultPort
	}
	return main.Address
}

// edge is a connection to an edge server.
type edge struct {
	*server
	peer   cluster.Peer
	client *engineClient
	live   atomic.Pointer[engineStatus]
	err    atomic.Pointer[string]
	busy   atomic.Bool

	lastTraffic time.Time // used by one goroutine at a time, see busy
}

// status returns nil while the edge does not answer.
func (x *edge) status() *engineStatus {
	if x.err.Load() != nil {
		return nil
	}
	return x.live.Load()
}

func (s *Server) edgeList() []*edge {
	s.edgeMu.Lock()
	defer s.edgeMu.Unlock()
	return s.edges
}

// reloadEdges takes over changes from the database and keeps connections.
func (s *Server) reloadEdges(list []*server) []*edge {
	s.edgeMu.Lock()
	defer s.edgeMu.Unlock()
	var out []*edge
	for _, x := range list {
		p := cluster.Peer{Address: x.Address, Fingerprint: x.fingerprint, Token: x.control}
		n := &edge{server: x, peer: p}
		if i := slices.IndexFunc(s.edges, func(o *edge) bool { return o.ID == x.ID && o.peer == p }); i >= 0 {
			if *s.edges[i].server == *x {
				out = append(out, s.edges[i])
				continue
			}
			n.client = s.edges[i].client
			n.live.Store(s.edges[i].live.Load())
			n.err.Store(s.edges[i].err.Load())
		} else {
			n.client = &engineClient{p.Client(30 * time.Second)}
		}
		out = append(out, n)
	}
	s.edges = out
	return out
}

// edgeLoop keeps all edges up to date. One that hangs delays nobody else.
func (s *Server) edgeLoop(ctx context.Context) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		if err := s.syncEdges(ctx, &wg); err != nil && ctx.Err() == nil {
			slog.Error("edge servers", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.edgesNow:
		}
	}
}

func (s *Server) syncEdges(ctx context.Context, wg *sync.WaitGroup) error {
	main, list, err := s.loadServers(ctx, s.db)
	if err != nil {
		return err
	}
	edges := s.reloadEdges(list)
	live := s.live.Load()
	if len(edges) == 0 || live == nil {
		return nil // the certificate of the main server is not known yet
	}
	snap, err := s.buildSnapshot(ctx, s.db)
	if err != nil {
		return err
	}
	set, err := s.settings(ctx)
	if err != nil {
		return err
	}
	for _, x := range edges {
		if x.busy.Swap(true) {
			continue
		}
		wg.Go(func() {
			defer x.busy.Store(false)
			c, cancel := context.WithTimeout(ctx, 20*time.Second)
			defer cancel()
			before := x.live.Load() // an older edge would refuse video stations
			err := s.syncEdge(c, x, edgeSnapshot(snap, x.server, cluster.Peer{Address: mainAddress(main, set), Fingerprint: live.Fingerprint, Token: x.relay}, before != nil && before.Video), live)
			if ctx.Err() != nil {
				return
			}
			if err != nil && x.err.Load() == nil {
				slog.Error("edge server", "edge", x.ID, "err", err)
			} else if err == nil && x.err.Load() != nil {
				slog.Info("edge server works again", "edge", x.ID)
			}
			setErr(&x.err, err)
		})
	}
	return nil
}

func (s *Server) syncEdge(ctx context.Context, x *edge, snap *config.Snapshot, main *engineStatus) error {
	st, err := x.client.status(ctx)
	if err != nil {
		return err
	}
	x.live.Store(st)
	if err := putConfig(ctx, x.client, snap, st.ConfigHash); err != nil {
		return err
	}
	if time.Since(x.lastTraffic) >= 15*time.Second {
		x.lastTraffic = time.Now()
		if err := s.recordLive(ctx, x.ID, st); err != nil {
			return err
		}
	}
	return s.sendGeo(x, st, main)
}

// sendGeo gives an edge the same location databases as the main server, and
// takes them away when they are gone here.
func (s *Server) sendGeo(x *edge, st, main *engineStatus) error {
	for _, file := range []string{geo.CityFile, geo.ASNFile} {
		here, there := main.GeoBuilt[file], st.GeoBuilt[file]
		if here.Equal(there) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		if here.IsZero() {
			if err := x.client.do(ctx, "DELETE", "/v1/geo/"+file, nil, nil); err != nil {
				return err
			}
			continue
		}
		f, err := os.Open(filepath.Join(s.geoDir(), file))
		if err != nil {
			return err
		}
		defer f.Close()
		req, err := http.NewRequestWithContext(ctx, "PUT", "http://engine/v1/geo/"+file, f)
		if err != nil {
			return err
		}
		r, err := x.peer.Client(0).Do(req)
		if err != nil {
			return err
		}
		r.Body.Close()
		if r.StatusCode != http.StatusNoContent {
			return errors.New("location database refused: " + r.Status)
		}
		slog.Info("location database sent", "edge", x.ID, "file", file)
	}
	return nil
}

func (s *Server) edgeListeners() (n int64) {
	for _, x := range s.edgeList() {
		if st := x.status(); st != nil {
			n += st.Listeners
		}
	}
	return n
}

// listeners asks all servers. An edge that does not answer is left out.
func (s *Server) listeners(ctx context.Context, station string) ([]engineListener, error) {
	list, err := s.engine.listeners(ctx, station)
	if err != nil {
		return nil, err
	}
	for i := range list {
		list[i].Server = s.cfg.ServerID
	}
	for _, x := range s.edgeList() {
		if x.status() == nil {
			continue
		}
		more, err := x.client.listeners(ctx, station)
		if err != nil {
			slog.Warn("listeners of an edge server", "edge", x.ID, "err", err)
		}
		for i := range more {
			more[i].Server = x.ID
		}
		list = append(list, more...)
	}
	return append(list, s.videoListeners(ctx, station)...), nil
}

// kick disconnects a listener or viewer on whichever server it is.
func (s *Server) kick(ctx context.Context, path string) error {
	err := s.engine.do(ctx, "DELETE", path, nil, nil)
	for _, x := range s.edgeList() {
		if err == nil {
			return nil
		}
		if x.status() != nil {
			err = x.client.do(ctx, "DELETE", path, nil, nil)
		}
	}
	if err != nil && s.videoStatus() != nil {
		err = s.video.do(ctx, "DELETE", path, nil, nil)
	}
	return err
}

func (s *Server) certificates(ctx context.Context) (out []map[string]any, err error) {
	if err := s.engine.do(ctx, "GET", "/v1/certificates", nil, &out); err != nil {
		return nil, err
	}
	for _, c := range out {
		c["server"] = s.cfg.ServerID
	}
	for _, x := range s.edgeList() {
		var more []map[string]any
		if x.status() != nil && x.client.do(ctx, "GET", "/v1/certificates", nil, &more) == nil {
			for _, c := range more {
				c["server"] = x.ID
			}
			out = append(out, more...)
		}
	}
	return out, nil
}

type serverView struct {
	*server
	Online      bool       `json:"online"`
	Error       string     `json:"error,omitempty"`
	Version     string     `json:"version,omitempty"`
	Started     *time.Time `json:"started,omitempty"`
	Listeners   int64      `json:"listeners"`
	Viewers     int64      `json:"viewers"` // of video, on an edge
	Memory      int64      `json:"memory_bytes"`
	Backlog     int64      `json:"backlog_bytes"`
	OriginError string     `json:"origin_error,omitempty"`
}

func (v *serverView) fill(st *engineStatus, err *string) {
	if v.Online = st != nil && err == nil; err != nil {
		v.Error = *err
	}
	if st == nil {
		return
	}
	v.Version, v.Started, v.Memory = st.Version, &st.Started, st.Memory
	v.Backlog = st.AccessBacklog + st.StatsBacklog
	if v.Online {
		v.Listeners, v.Viewers = st.Listeners, st.Viewers
	}
	if st.OriginError != nil {
		v.OriginError = *st.OriginError
	}
}

func (c *call) serverList() error {
	main, list, err := c.S.loadServers(c.ctx(), c.S.db)
	if err != nil {
		return err
	}
	set, err := c.S.settings(c.ctx())
	if err != nil {
		return err
	}
	main.Address = mainAddress(main, set)
	m := serverView{server: main}
	m.fill(c.S.live.Load(), c.S.liveErr.Load())
	out := []serverView{m}
	edges := c.S.edgeList()
	for _, x := range list {
		v := serverView{server: x}
		if i := slices.IndexFunc(edges, func(e *edge) bool { return e.ID == x.ID }); i >= 0 {
			v.fill(edges[i].live.Load(), edges[i].err.Load())
		}
		out = append(out, v)
	}
	return c.json(out)
}

func cleanURL(s string) string { return strings.TrimSuffix(strings.ToLower(strings.TrimSpace(s)), "/") }

// saveServers runs f and accepts the result only if it is a valid configuration.
func (c *call) saveServers(action, target string, detail any, f func(tx pgx.Tx) error) error {
	err := c.tx(func(tx pgx.Tx) error {
		if err := f(tx); err != nil {
			return err
		}
		if _, err := c.S.buildSnapshot(c.ctx(), tx); err != nil {
			return invalid("%v", err)
		}
		return c.audit(tx, action, target, detail)
	})
	if err == nil {
		c.S.changed()
		poke(c.S.archiveNow)
	}
	return err
}

func (c *call) serverAdd() error {
	var in struct {
		Code         string `json:"code"`
		Name         string `json:"name"`
		PublicURL    string `json:"public_url"`
		MaxListeners int    `json:"max_listeners"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	j, err := cluster.ParseCode(in.Code)
	if err != nil {
		return fail(http.StatusBadRequest, "join_code", err.Error())
	}
	main, _, err := c.S.loadServers(c.ctx(), c.S.db)
	if err != nil {
		return err
	}
	set, err := c.S.settings(c.ctx())
	if err != nil {
		return err
	}
	if j.ID == c.S.cfg.ServerID {
		return fail(http.StatusConflict, "server_id", "the edge has the same id as the main server")
	}
	if mainAddress(main, set) == "" {
		return fail(http.StatusBadRequest, "main_address", "set the address of the main server first")
	}
	// Try the connection now, while the administrator is looking.
	st, err := (&engineClient{j.Client(10 * time.Second)}).status(c.ctx())
	if err != nil {
		slog.Warn("new edge server not reachable", "edge", j.ID, "err", err)
		return fail(http.StatusBadGateway, "edge_unreachable", "the edge server cannot be reached: "+err.Error())
	}
	if !st.Edge {
		return fail(http.StatusBadRequest, "join_code", "this is not an edge server")
	}
	in.PublicURL = cleanURL(in.PublicURL)
	err = c.saveServers("server_added", j.ID, map[string]any{"address": j.Address, "public_url": in.PublicURL}, func(tx pgx.Tx) error {
		if _, err := tx.Exec(c.ctx(), `INSERT INTO servers (id, name, edge, address, fingerprint, control_token, relay_token, public_url, max_listeners) VALUES ($1, $2, true, $3, $4, $5, $6, $7, $8)`,
			j.ID, strings.TrimSpace(in.Name), j.Address, j.Fingerprint, c.S.box.seal(j.Token), c.S.box.seal(cluster.NewToken()), in.PublicURL, in.MaxListeners); err != nil {
			return err
		}
		_, err := tx.Exec(c.ctx(), `UPDATE servers SET hls_key = $2 WHERE id = $1 AND hls_key = ''`, c.S.cfg.ServerID, c.S.box.seal(cluster.NewToken()))
		return err
	})
	if err != nil {
		return err
	}
	c.W.WriteHeader(http.StatusCreated)
	return c.json(map[string]string{"id": j.ID})
}

func (c *call) serverUpdate() error {
	var in struct {
		Name         string `json:"name"`
		PublicURL    string `json:"public_url"`
		MaxListeners int    `json:"max_listeners"`
		Paused       bool   `json:"paused"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	id := c.R.PathValue("id")
	in.PublicURL = cleanURL(in.PublicURL)
	if err := c.saveServers("server_updated", id, in, func(tx pgx.Tx) error {
		t, err := tx.Exec(c.ctx(), `UPDATE servers SET name = $2, public_url = $3, max_listeners = $4, paused = $5 WHERE id = $1 AND edge`,
			id, strings.TrimSpace(in.Name), in.PublicURL, in.MaxListeners, in.Paused)
		if err == nil && t.RowsAffected() == 0 {
			return errNotFound
		}
		return err
	}); err != nil {
		return err
	}
	return c.done()
}

func (c *call) serverMain() error {
	var in struct {
		Name       string `json:"name"`
		Address    string `json:"address"`
		MainServes bool   `json:"main_serves"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	if in.Address = strings.TrimSpace(in.Address); in.Address != "" && !cluster.ValidAddress(in.Address) {
		return invalid("the address must look like yayin.example.com:%s", cluster.DefaultPort)
	}
	if err := c.saveServers("server_updated", c.S.cfg.ServerID, in, func(tx pgx.Tx) error {
		_, err := tx.Exec(c.ctx(), `UPDATE servers SET name = $2, address = $3, main_serves = $4 WHERE id = $1`, c.S.cfg.ServerID, strings.TrimSpace(in.Name), in.Address, in.MainServes)
		return err
	}); err != nil {
		return err
	}
	return c.done()
}

// serverDelete removes an edge. Its last traffic records are collected only
// when it was paused and its listeners have left; ?force=1 gives them up.
func (c *call) serverDelete() error {
	id := c.R.PathValue("id")
	for _, x := range c.S.edgeList() {
		if x.ID != id {
			continue
		}
		st := x.status()
		if c.R.URL.Query().Get("force") != "1" && (st == nil || !x.Paused || st.Listeners+st.Viewers > 0) {
			return fail(http.StatusConflict, "not_drained", "pause the server first and wait until its listeners have left")
		}
		if st != nil {
			if err := c.S.collectAll(c.ctx(), x); err != nil {
				slog.Warn("last records of an edge server", "edge", id, "err", err)
				if c.R.URL.Query().Get("force") != "1" {
					return fail(http.StatusConflict, "not_collected", "the last records of this server have not been collected yet: "+err.Error())
				}
			}
			snap, err := c.S.buildSnapshot(c.ctx(), c.S.db)
			if err != nil {
				return err
			}
			// It keeps the rules for its records but no stations.
			last, err := json.Marshal(config.Snapshot{Limits: snap.Limits, Stations: []config.Station{}})
			if err != nil {
				return err
			}
			defer x.client.do(context.WithoutCancel(c.ctx()), "PUT", "/v1/config", last, nil)
		}
	}
	if err := c.saveServers("server_removed", id, nil, func(tx pgx.Tx) error {
		t, err := tx.Exec(c.ctx(), `DELETE FROM servers WHERE id = $1 AND edge`, id)
		if err == nil && t.RowsAffected() == 0 {
			return errNotFound
		}
		return err // the positions stay: if the server is added again, nothing counts twice
	}); err != nil {
		return err
	}
	return c.done()
}

// collectAll fetches everything an edge still has and waits a moment for the
// 5651 archive to do the same.
func (s *Server) collectAll(ctx context.Context, x *edge) error {
	if s.stats != nil {
		free := false
		err := s.unlessBackup(ctx, func() error {
			free = true
			return errors.Join(s.drain(ctx, x.client, x.ID, "stats"), s.drain(ctx, x.client, x.ID, "access"))
		})
		if err != nil {
			return err
		}
		if !free {
			return fail(http.StatusConflict, "backup_running", "a backup is being made, try again in some minutes")
		}
	}
	set, err := s.settings(ctx)
	if err != nil || !set.Law5651.Enabled {
		return err
	}
	for end := time.Now().Add(15 * time.Second); ; {
		st, err := x.client.status(ctx)
		if err != nil {
			return err
		}
		if st.ArchiveUnread == 0 {
			return nil
		}
		if time.Now().After(end) {
			return errors.New("the 5651 archive has not read all traffic records")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}
