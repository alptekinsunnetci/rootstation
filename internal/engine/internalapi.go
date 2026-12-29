package engine

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"rootstation.com/broadcast-server/internal/agent"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/geo"
	"rootstation.com/broadcast-server/internal/stream"
)

type mountStatus struct {
	Station    string             `json:"station"`
	Mount      string             `json:"mount"`
	State      string             `json:"state"`
	Codec      string             `json:"codec,omitempty"`
	SampleRate int                `json:"sample_rate,omitempty"`
	Channels   int                `json:"channels,omitempty"`
	Bitrate    int                `json:"bitrate_kbps,omitempty"`
	Title      string             `json:"title"`
	Listeners  int                `json:"listeners"`
	HLS        int                `json:"hls_listeners"`
	Peak       int                `json:"listener_peak"`
	BytesOut   int64              `json:"bytes_sent"`
	BytesIn    int64              `json:"bytes_received"`
	Skipped    int64              `json:"chunks_skipped"`
	Source     bool               `json:"source_connected"`
	SourceFrom time.Time          `json:"source_since,omitzero"`
	Encoder    string             `json:"encoder,omitempty"`
	Renditions []*renditionStatus `json:"renditions,omitempty"`
	HLSCopy    *renditionStatus   `json:"hls_copy,omitempty"` // for formats that HLS cannot carry
}

func (e *Engine) mountStatus(m *mount) mountStatus {
	m.mu.Lock()
	info := m.info
	s := mountStatus{Listeners: len(m.listeners) + m.hlsListeners, HLS: m.hlsListeners, Peak: m.peak}
	m.mu.Unlock()
	s.Station, s.Mount, s.State = m.station.id, m.name, m.State().String()
	s.BytesOut, s.BytesIn, s.Skipped = m.bytesOut.Load(), m.bytesIn.Load(), m.skipped.Load()
	if m.Source() != nil {
		s.Source, s.SourceFrom, s.Encoder = true, info.Started, info.UserAgent
	}
	if p := m.Program(); p != nil {
		s.Codec, s.SampleRate, s.Channels = p.Format.Name(), p.Format.SampleRate, p.Format.Channels
		s.Bitrate, s.Title = bitrate(p), m.Title().Text
	}
	s.HLSCopy = m.copy.Load()
	for _, x := range m.renditions() {
		if e.cfg.Edge && x.r.Running() {
			x.set("running", "")
		} else if e.cfg.Edge {
			x.set("waiting", "")
		}
		s.Renditions = append(s.Renditions, x.status.Load())
	}
	return s
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

// internalHandler serves the API for the panel and Prometheus. Changes are
// only accepted over the unix socket, which file permissions protect; the
// loopback port is readable by every local user.
func (e *Engine) internalHandler(trusted bool) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		e.writeMetrics(w)
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		hash := ""
		if h := e.configHash.Load(); h != nil {
			hash = *h
		}
		_, rss := processUsage()
		out := []mountStatus{}
		for _, m := range *e.order.Load() {
			out = append(out, e.mountStatus(m))
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"server_id": e.cfg.ServerID, "version": Version, "started": e.started,
			"listeners": e.metrics.listeners.Load(), "mounts": out, "config_hash": hash,
			"memory_bytes": rss, "events_dropped": e.access.Dropped.Load() + e.stats.Dropped.Load(),
			"event_write_failures": e.access.WriteFails.Load() + e.stats.WriteFails.Load(),
			"edge":                 e.cfg.Edge, "fingerprint": e.identity.Fingerprint, "edges": e.edgeStatus(), "origin_error": e.originErr.Load(),
			"video": e.cfg.VideoDir != "" || e.cfg.Edge, "viewers": e.video.edge.count(), "video_error": e.video.err.Load(),
			"access_backlog_bytes": e.access.Backlog(), "stats_backlog_bytes": e.stats.Backlog(), "archive_unread_bytes": e.access.Unread(ConsumerArchive), "geo_built": e.geo.Built(),
		})
	})
	mux.HandleFunc("GET /v1/certificates", func(w http.ResponseWriter, _ *http.Request) {
		list := []certStatus{}
		if e.certs != nil {
			list = e.certs.status()
		}
		writeJSON(w, http.StatusOK, list)
	})
	if !trusted {
		return mux
	}
	mux.HandleFunc("GET /v1/listeners", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, e.listenerList(r.URL.Query().Get("station")))
	})
	mux.HandleFunc("DELETE /v1/listeners/{station}/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !e.kickListener(r.PathValue("station"), r.PathValue("id")) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "listener not found"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /v1/sources/{station}/{mount}", func(w http.ResponseWriter, r *http.Request) {
		m := e.lookup("/" + r.PathValue("station") + "/" + r.PathValue("mount"))
		var src *stream.Source
		if m != nil {
			src = m.Source()
		}
		if src == nil {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no source connected"})
			return
		}
		src.Kick()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /v1/certificates/{domain}/renew", func(w http.ResponseWriter, r *http.Request) {
		if e.certs == nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "HTTPS is not enabled"})
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
		defer cancel()
		if err := e.certs.renew(ctx, r.PathValue("domain")); err != nil {
			writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /v1/spool/{name}", func(w http.ResponseWriter, r *http.Request) {
		s := e.spool(r.PathValue("name"))
		c, err := events.ParseCursor(r.URL.Query().Get("after"))
		if s == nil || err != nil {
			http.Error(w, "unknown spool or bad cursor", http.StatusBadRequest)
			return
		}
		b, next, err := s.Read(c, 4<<20)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("X-Cursor", next.String())
		w.Write(b)
	})
	mux.HandleFunc("POST /v1/spool/{name}/ack", func(w http.ResponseWriter, r *http.Request) {
		s := e.spool(r.PathValue("name"))
		c, err := events.ParseCursor(r.URL.Query().Get("cursor"))
		who := r.URL.Query().Get("consumer")
		if s == nil || err != nil || who != ConsumerPanel && who != ConsumerArchive {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if err := s.Ack(who, c); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT /v1/config", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<20))
		if err == nil {
			err = e.ApplyJSON(b)
		}
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func (e *Engine) spool(name string) *events.Spool {
	switch name {
	case "access":
		return e.access
	case "stats":
		return e.stats
	}
	return nil
}

// listenerInfo contains a full IP address. The panel decides who may see it.
type listenerInfo struct {
	ID      string `json:"id"`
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

func (e *Engine) listenerList(station string) []listenerInfo {
	out := []listenerInfo{}
	for _, m := range *e.order.Load() {
		if station != "" && m.station.id != station {
			continue
		}
		m.mu.Lock()
		for l := range m.listeners {
			out = append(out, listenerInfo{ID: l.id, Station: m.station.id, Mount: m.name, Kind: "icecast", IP: l.access.SrcIP,
				Agent: l.agent, Player: agent.Classify(l.agent).Player, Device: agent.Classify(l.agent).Device, Place: l.where, Since: l.started, Bytes: l.bytes.Load(), Skipped: l.skipped.Load()})
		}
		m.mu.Unlock()
	}
	e.hls.mu.Lock()
	defer e.hls.mu.Unlock()
	for _, s := range e.hls.byID {
		if s.kicked.IsZero() && (station == "" || s.mount.station.id == station) {
			out = append(out, listenerInfo{ID: s.publicID, Station: s.mount.station.id, Mount: s.mount.name, Kind: "hls",
				IP: s.access.SrcIP, Agent: s.agent, Player: agent.Classify(s.agent).Player, Device: agent.Classify(s.agent).Device, Place: s.where, Since: s.started, Bytes: s.total})
		}
	}
	return out
}

func (e *Engine) kickListener(station, id string) bool {
	for _, m := range *e.order.Load() {
		if m.station.id != station {
			continue
		}
		m.mu.Lock()
		for l := range m.listeners {
			if l.id == id {
				m.mu.Unlock()
				l.Kick("kicked")
				return true
			}
		}
		m.mu.Unlock()
	}
	e.hls.mu.Lock()
	defer e.hls.mu.Unlock()
	for sid, s := range e.hls.byID {
		if s.publicID == id && s.mount.station.id == station {
			s.kicked = time.Now()
			e.endHLS(sid, s, "kicked")
			e.hls.byID[sid] = s // keeps refusing the id until the sweeper forgets it
			return true
		}
	}
	return false
}
