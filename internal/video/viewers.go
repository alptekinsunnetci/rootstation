package video

import (
	"errors"
	"net/http"
	"net/netip"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/agent"
	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/geo"
	"rootstation.com/broadcast-server/internal/realtime"
	"rootstation.com/broadcast-server/internal/stream"
	"rootstation.com/broadcast-server/internal/videolink"
)

// A viewer has no lasting connection. He is counted through the session id in
// his addresses and is considered gone after some seconds of silence.

const (
	maxSessions   = 100_000
	perAddress    = 500              // even without a limit in the settings
	recordingIdle = 90 * time.Second // players fetch recordings far ahead
	kickedMinutes = 5 * time.Minute  // a viewer who was sent away stays away for so long
)

type viewers struct {
	mu     sync.Mutex
	byKey  map[string]*viewer
	byAddr map[netip.Prefix]int
	n      int // who watch now
}

type viewer struct {
	st       *station
	publicID string // shown in the panel instead of the secret session id
	kind     string
	agent    string
	where    geo.Place
	addr     netip.Prefix
	access   events.Access
	started  time.Time
	last     time.Time
	bytes    int64
	kicked   time.Time
	server   string           // where he watches; empty: here
	rtc      *realtime.Viewer // or nil
	open     int              // requests that are running
	load     videolink.Allowance
}

var (
	errKicked = errors.New("disconnected by the station")
	errFull   = errors.New("full")
	errQuota  = errors.New("the traffic of this month is used up")
	errGreedy = errors.New("too much at the same time")
)

// touch finds or starts the session of a request.
func (s *Service) touch(r *request, st *station, sid, kind string) (*viewer, error) {
	now := time.Now()
	ip := r.client.Addr().Unmap()
	key := sid + " " + ip.String() // a link that was passed on is another viewer
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	if v := s.viewers.byKey[sid]; v != nil {
		return nil, errKicked
	}
	if v := s.viewers.byKey[key]; v != nil && v.st == st {
		v.last = now
		return v, nil
	}
	snap, c := s.snap.Load(), st.cfg.Load()
	addr := auth.Key(ip)
	over := func(n, limit int) bool { return limit > 0 && n >= limit }
	switch mine := s.viewers.byAddr[addr]; {
	case c.NoNewListeners:
		return nil, errQuota
	case over(s.viewers.n, snap.Limits.MaxViewers), over(st.viewers+st.watching, c.MaxListeners), len(s.viewers.byKey) >= maxSessions,
		r.edge == "" && snap.Limits.VideoMbps > 0 && s.rate.mbps.Load() >= int64(snap.Limits.VideoMbps):
		return nil, errFull
	case over(mine, snap.Limits.MaxListenersPerIP), mine >= perAddress:
		return nil, errors.New("too many viewers at this address")
	}
	v := &viewer{st: st, publicID: newID(), kind: kind, agent: stream.CleanText(r.UserAgent(), 256), where: s.geo.Lookup(ip), addr: addr, access: r.access, started: now, last: now, server: r.edge}
	s.viewers.byKey[key] = v
	s.viewers.byAddr[addr]++
	s.viewers.n++
	if kind == kindRecording {
		st.watching++
	} else {
		st.viewers++
		st.peak, st.minPeak = max(st.peak, st.viewers), max(st.minPeak, st.viewers)
	}
	if !snap.Limits.LogHLSRequests {
		s.access.Append(v.access)
	}
	return v, nil
}

// admit counts a request of a viewer until sent is called. It reports false
// when he asks for more than anybody can watch.
func (s *Service) admit(v *viewer) bool {
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	if v.open >= videolink.PerViewer || !v.load.Take(0, v.st.cfg.Load().MaxBitrateKbps, time.Now()) {
		return false
	}
	v.open++
	return true
}

func (s *Service) spend(v *viewer, n int64) bool {
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	return v.load.Take(n, v.st.cfg.Load().MaxBitrateKbps, time.Now())
}

func (s *Service) sent(v *viewer, st *station, n int64) {
	s.metrics.bytesOut.Add(n)
	s.lineOut.Add(n)
	st.bytesOut.Add(n)
	s.viewers.mu.Lock()
	v.bytes += n
	v.open--
	s.viewers.mu.Unlock()
}

// end must be called with the table locked.
func (s *Service) end(key string, v *viewer, reason string) {
	delete(s.viewers.byKey, key)
	if v.rtc != nil {
		v.rtc.Close()
	}
	if s.viewers.byAddr[v.addr]--; s.viewers.byAddr[v.addr] <= 0 {
		delete(s.viewers.byAddr, v.addr)
	}
	s.viewers.n--
	if v.kind == kindRecording {
		v.st.watching--
	} else {
		v.st.viewers--
	}
	c := agent.Classify(v.agent)
	// Times are cut to seconds, so that they do not lead to the access record.
	s.stats.Append(events.Stat{Session: &events.Session{
		ServerID: s.cfg.ServerID, Station: v.st.id, Mount: Mount, Kind: v.kind,
		Start: v.started.UTC().Truncate(time.Second), End: v.last.UTC().Truncate(time.Second),
		Seconds: int64(v.last.Sub(v.started).Round(time.Second) / time.Second), Bytes: v.bytes,
		Country: v.where.Country, City: v.where.City, ASN: v.where.ASN, ASOrg: v.where.ASOrg,
		Player: c.Player, Device: c.Device, Reason: reason,
	}})
	if !s.snap.Load().Limits.LogHLSRequests {
		a := v.access
		a.Phase, a.End, a.BytesSent, a.Reason = "close", v.last.UTC(), v.bytes, reason
		s.access.Append(a)
	}
}

// sweep ends sessions without a request since the given time; zero ends all.
func (s *Service) sweep(since time.Time) {
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	for key, v := range s.viewers.byKey {
		switch {
		case !v.kicked.IsZero():
			if since.IsZero() || time.Since(v.kicked) > kickedMinutes {
				delete(s.viewers.byKey, key)
			}
		case since.IsZero() || v.last.Before(since) && (v.kind != kindRecording || time.Since(v.last) > recordingIdle):
			s.end(key, v, "hls_idle")
		}
	}
}

func (s *Service) endViewers(st *station, reason string) {
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	for key, v := range s.viewers.byKey {
		if v.st == st && v.kicked.IsZero() {
			s.end(key, v, reason)
		}
	}
}

// leave ends the session of a player that says goodbye.
func (s *Service) leave(r *request, st *station, sid string) {
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	key := sid + " " + r.client.Addr().Unmap().String()
	if v := s.viewers.byKey[key]; v != nil && v.st == st {
		v.last = time.Now()
		s.end(key, v, "client_gone")
	}
}

func (s *Service) kickViewer(station, id string) bool {
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	for key, v := range s.viewers.byKey {
		if v.publicID == id && v.st.id == station && v.kicked.IsZero() {
			s.end(key, v, "kicked")
			v.kicked = time.Now()
			s.viewers.byKey[key[:sidLength]] = v // the bare id refuses every address
			return true
		}
	}
	return false
}

// sentAway reports whether the station has ended this session a moment ago.
func (s *Service) sentAway(sid string) bool {
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	return s.viewers.byKey[sid] != nil // the bare id, see kickViewer
}

// viewerInfo contains a full address. The panel decides who may see it.
type viewerInfo struct {
	ID      string `json:"id"`
	Server  string `json:"server,omitempty"` // an edge server
	Station string `json:"station"`
	Mount   string `json:"mount"`
	Kind    string `json:"kind"`
	IP      string `json:"ip"`
	Agent   string `json:"agent"`
	Player  string `json:"player"`
	Device  string `json:"device"`
	geo.Place
	Since   time.Time `json:"since"`
	Bytes   int64     `json:"bytes"`
	Skipped int64     `json:"skipped"`
}

func (s *Service) viewerList(station string) []viewerInfo {
	out := []viewerInfo{}
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	for _, v := range s.viewers.byKey {
		if v.kicked.IsZero() && (station == "" || v.st.id == station) {
			c := agent.Classify(v.agent)
			out = append(out, viewerInfo{ID: v.publicID, Server: v.server, Station: v.st.id, Mount: Mount, Kind: v.kind, IP: v.access.SrcIP, Agent: v.agent,
				Player: c.Player, Device: c.Device, Place: v.where, Since: v.started, Bytes: v.bytes})
		}
	}
	return out
}

func (s *Service) recordMinute(at time.Time) {
	for _, st := range *s.stations.Load() {
		s.viewers.mu.Lock()
		n, peak := st.viewers, st.minPeak
		st.minPeak = n
		s.viewers.mu.Unlock()
		state, _ := st.state()
		if peak == 0 && state == Idle {
			continue
		}
		s.stats.Append(events.Stat{Minute: &events.Minute{ServerID: s.cfg.ServerID, At: at.UTC(), Station: st.id, Mount: Mount, Listeners: n, Peak: peak, HLS: n, State: state}})
	}
}

// refusal answers a viewer who cannot watch.
func refusal(w http.ResponseWriter, err error) {
	status, wait := http.StatusServiceUnavailable, "30"
	switch {
	case errors.Is(err, errKicked):
		status = http.StatusForbidden
	case errors.Is(err, errGreedy):
		status, wait = http.StatusTooManyRequests, "2"
	}
	w.Header().Set("Retry-After", wait)
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, err.Error(), status)
}
