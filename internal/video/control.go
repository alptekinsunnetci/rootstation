package video

import (
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"rootstation.com/broadcast-server/internal/events"
)

// stationStatus is what the panel shows. The first fields are named like
// those of a radio mount, so that traffic is counted in the same way.
type stationStatus struct {
	Station    string    `json:"station"`
	Mount      string    `json:"mount"`
	State      string    `json:"state"`
	Listeners  int       `json:"listeners"`
	HLS        int       `json:"hls_listeners"`
	Peak       int       `json:"listener_peak"`
	BytesOut   int64     `json:"bytes_sent"`
	BytesIn    int64     `json:"bytes_received"`
	Source     bool      `json:"source_connected"`
	SourceFrom time.Time `json:"source_since,omitzero"`
	Encoder    string    `json:"encoder,omitempty"`

	Protocol  string   `json:"protocol,omitempty"`
	Encrypted bool     `json:"encrypted"`
	Bitrate   int      `json:"video_kbps,omitempty"`
	Width     int      `json:"width,omitempty"`
	Height    int      `json:"height,omitempty"`
	FPS       float64  `json:"fps,omitempty"`
	KeyEvery  float64  `json:"keyframe_seconds,omitempty"`
	Codecs    string   `json:"codecs,omitempty"`
	Sound     bool     `json:"sound"`
	Problem   *problem `json:"problem,omitempty"`
	Line      *line    `json:"line,omitempty"` // only for SRT

	Qualities      []int  `json:"qualities,omitempty"` // that can be watched now
	QualityKbps    int    `json:"quality_kbps,omitempty"`
	QualityProblem string `json:"quality_problem,omitempty"`

	Targets []targetStatus `json:"targets,omitempty"` // other platforms
	Instant *instantStatus `json:"webrtc,omitempty"`

	Recording     bool     `json:"recording"`
	RecordProblem *problem `json:"record_problem,omitempty"`
	Watching      int      `json:"recording_viewers"`
}

func (st *station) status() stationStatus {
	o := stationStatus{Station: st.id, Mount: Mount, BytesOut: st.bytesOut.Load(), BytesIn: st.bytesIn.Load()}
	state, src := st.state()
	o.State = state
	if src != nil {
		o.Source, o.SourceFrom, o.Encoder, o.Protocol, o.Encrypted = true, src.started, src.encoder, src.via, src.secure
		if src.srt != nil {
			x := src.srt.Stats()
			o.Line = &line{float64(x.RTT.Microseconds()) / 1000, x.Latency.Milliseconds(), x.Packets, x.Again, x.Lost}
		}
	}
	if l, ok := st.live.Status(); ok {
		v := l.Head.Video
		o.Bitrate, o.Width, o.Height, o.FPS, o.KeyEvery, o.Codecs, o.Sound = l.Kbps, v.Width, v.Height, l.FPS, l.KeyEvery, l.Head.Codecs(), l.Head.Audio != nil
	}
	for _, q := range st.ladder.ready() {
		o.Qualities = append(o.Qualities, q.height)
	}
	o.Targets, o.Instant = st.others.states(), st.instant.status()
	st.ladder.mu.Lock()
	o.QualityKbps, o.QualityProblem = st.ladder.made, st.ladder.problem
	st.ladder.mu.Unlock()
	st.mu.Lock()
	o.Problem, o.RecordProblem, o.Recording = st.problem, st.recProb, st.recording.Load()
	st.mu.Unlock()
	st.s.viewers.mu.Lock()
	o.Listeners, o.HLS, o.Peak, o.Watching = st.viewers, st.viewers, st.peak, st.watching
	st.s.viewers.mu.Unlock()
	return o
}

// controlHandler is the API for the panel, on a socket that only it can open.
func (s *Service) controlHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET /metrics", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		s.writeMetrics(w)
	})
	mux.HandleFunc("GET /v1/status", func(w http.ResponseWriter, _ *http.Request) {
		hash := ""
		if h := s.configHash.Load(); h != nil {
			hash = *h
		}
		list := []stationStatus{}
		for _, st := range *s.stations.Load() {
			list = append(list, st.status())
		}
		slices.SortFunc(list, func(a, b stationStatus) int { return strings.Compare(a.Station, b.Station) })
		s.viewers.mu.Lock()
		n := s.viewers.n
		s.viewers.mu.Unlock()
		writeJSON(w, http.StatusOK, map[string]any{
			"server_id": s.cfg.ServerID, "version": Version, "started": s.started, "listeners": n, "mounts": list, "config_hash": hash,
			"memory_bytes": residentMemory(), "mbps": s.rate.mbps.Load(), "events_dropped": s.access.Dropped.Load() + s.stats.Dropped.Load(),
			"event_write_failures": s.access.WriteFails.Load() + s.stats.WriteFails.Load(),
			"access_backlog_bytes": s.access.Backlog(), "stats_backlog_bytes": s.stats.Backlog(), "archive_unread_bytes": s.access.Unread(events.ConsumerArchive),
		})
	})
	mux.HandleFunc("PUT /v1/config", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<20))
		if err == nil {
			err = s.ApplyJSON(b)
		}
		answer(w, err)
	})
	mux.HandleFunc("GET /v1/listeners", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, s.viewerList(r.URL.Query().Get("station")))
	})
	mux.HandleFunc("DELETE /v1/listeners/{station}/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !s.kickViewer(r.PathValue("station"), r.PathValue("id")) {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "viewer not found"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("DELETE /v1/sources/{station}/{mount}", func(w http.ResponseWriter, r *http.Request) {
		if st := s.station(r.PathValue("station")); st == nil || !st.kick("kicked") {
			writeJSON(w, http.StatusNotFound, map[string]string{"error": "no encoder connected"})
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	s.controlRecordings(mux)
	mux.HandleFunc("GET /v1/spool/{name}", func(w http.ResponseWriter, r *http.Request) {
		p := s.spool(r.PathValue("name"))
		c, err := events.ParseCursor(r.URL.Query().Get("after"))
		if p == nil || err != nil {
			http.Error(w, "unknown spool or bad cursor", http.StatusBadRequest)
			return
		}
		b, next, err := p.Read(c, 4<<20)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/x-ndjson")
		w.Header().Set("X-Cursor", next.String())
		w.Write(b)
	})
	mux.HandleFunc("POST /v1/spool/{name}/ack", func(w http.ResponseWriter, r *http.Request) {
		p := s.spool(r.PathValue("name"))
		c, err := events.ParseCursor(r.URL.Query().Get("cursor"))
		who := r.URL.Query().Get("consumer")
		if p == nil || err != nil || who != events.ConsumerPanel && who != events.ConsumerArchive {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		answer(w, p.Ack(who, c))
	})
	return mux
}

func answer(w http.ResponseWriter, err error) {
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) spool(name string) *events.Spool {
	switch name {
	case "access":
		return s.access
	case "stats":
		return s.stats
	}
	return nil
}

func (s *Service) writeMetrics(w io.Writer) {
	single := func(name, kind, help string, v any) {
		fmt.Fprintf(w, "# HELP rsbs_video_%s %s\n# TYPE rsbs_video_%s %s\nrsbs_video_%s %v\n", name, help, name, kind, name, v)
	}
	s.viewers.mu.Lock()
	n := s.viewers.n
	s.viewers.mu.Unlock()
	single("uptime_seconds", "gauge", "Seconds since start.", int64(time.Since(s.started).Seconds()))
	single("viewers", "gauge", "Viewers of all stations.", n)
	single("encoders", "gauge", "Connected encoders.", s.metrics.sources.Load())
	single("sent_bytes_total", "counter", "Bytes sent to viewers.", s.metrics.bytesOut.Load())
	single("received_bytes_total", "counter", "Bytes received from encoders.", s.metrics.bytesIn.Load())
	single("viewers_rejected_total", "counter", "Viewers over a limit.", s.metrics.rejected.Load())
	single("auth_failures_total", "counter", "Wrong stream keys.", s.metrics.authFailures.Load())
	single("events_dropped_total", "counter", "Access events lost.", s.access.Dropped.Load())
	single("resident_memory_bytes", "gauge", "Memory of the process.", residentMemory())
	list := *s.stations.Load()
	per := func(name, kind, help string, f func(stationStatus) any) {
		fmt.Fprintf(w, "# HELP rsbs_video_station_%s %s\n# TYPE rsbs_video_station_%s %s\n", name, help, name, kind)
		for _, st := range list {
			fmt.Fprintf(w, "rsbs_video_station_%s{station=%q} %v\n", name, st.id, f(st.status()))
		}
	}
	per("viewers", "gauge", "Viewers of the station.", func(o stationStatus) any { return o.Listeners })
	per("live", "gauge", "1 while the encoder sends.", func(o stationStatus) any {
		if o.State == Live {
			return 1
		}
		return 0
	})
	per("kbps", "gauge", "Bit rate of the encoder.", func(o stationStatus) any { return o.Bitrate })
	per("sent_bytes_total", "counter", "Bytes sent to viewers.", func(o stationStatus) any { return o.BytesOut })
	per("received_bytes_total", "counter", "Bytes received from the encoder.", func(o stationStatus) any { return o.BytesIn })
}
