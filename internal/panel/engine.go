package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

// engineClient talks to the engine over its unix socket.
type engineClient struct{ http *http.Client }

func newEngineClient(socket string) *engineClient {
	return &engineClient{&http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{Timeout: 3 * time.Second}).DialContext(ctx, "unix", socket)
		},
	}}}
}

type engineMount struct {
	Station    string          `json:"station"`
	Mount      string          `json:"mount"`
	State      string          `json:"state"`
	Codec      string          `json:"codec,omitempty"`
	SampleRate int             `json:"sample_rate,omitempty"`
	Channels   int             `json:"channels,omitempty"`
	Bitrate    int             `json:"bitrate_kbps,omitempty"`
	Title      string          `json:"title"`
	Listeners  int             `json:"listeners"`
	HLS        int             `json:"hls_listeners"`
	Peak       int             `json:"listener_peak"`
	BytesOut   int64           `json:"bytes_sent"`
	BytesIn    int64           `json:"bytes_received"`
	Skipped    int64           `json:"chunks_skipped"`
	Source     bool            `json:"source_connected"`
	SourceFrom time.Time       `json:"source_since,omitzero"`
	Encoder    string          `json:"encoder,omitempty"`
	Renditions []engineEncoder `json:"renditions,omitempty"`
	HLSCopy    *engineEncoder  `json:"hls_copy,omitempty"`

	// Only of video stations.
	Protocol  string        `json:"protocol,omitempty"`
	Encrypted bool          `json:"encrypted,omitempty"`
	VideoKbps int           `json:"video_kbps,omitempty"`
	Width     int           `json:"width,omitempty"`
	Height    int           `json:"height,omitempty"`
	FPS       float64       `json:"fps,omitempty"`
	KeyEvery  float64       `json:"keyframe_seconds,omitempty"`
	Codecs    string        `json:"codecs,omitempty"`
	Sound     bool          `json:"sound,omitempty"`
	Problem   *videoProblem `json:"problem,omitempty"`

	Qualities      []int  `json:"qualities,omitempty"`
	QualityKbps    int    `json:"quality_kbps,omitempty"`
	QualityProblem string `json:"quality_problem,omitempty"`

	WebRTC *struct {
		Viewers int    `json:"viewers"`
		Problem string `json:"problem,omitempty"`
	} `json:"webrtc,omitempty"`

	Line    *videoLine    `json:"line,omitempty"`    // of SRT
	Targets []targetState `json:"targets,omitempty"` // other platforms

	Recording     bool          `json:"recording,omitempty"`
	RecordProblem *videoProblem `json:"record_problem,omitempty"`
	Watching      int           `json:"recording_viewers,omitempty"`
}

// videoProblem is why the last encoder was refused or cut off.
type videoProblem struct {
	At   time.Time `json:"at"`
	Code string    `json:"code"`
}

type videoLine struct {
	RTT     float64 `json:"rtt_ms"`
	Latency int64   `json:"latency_ms"`
	Packets int64   `json:"packets"`
	Again   int64   `json:"repeated"`
	Lost    int64   `json:"lost"`
}

type targetState struct {
	ID      string    `json:"id"`
	State   string    `json:"state"`
	Since   time.Time `json:"since"`
	Problem string    `json:"problem,omitempty"`
	Detail  string    `json:"detail,omitempty"`
}

type engineEncoder struct {
	Kbps  int    `json:"bitrate_kbps"`
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

type engineStatus struct {
	ServerID      string               `json:"server_id"`
	Version       string               `json:"version"`
	Started       time.Time            `json:"started"`
	Listeners     int64                `json:"listeners"`
	ConfigHash    string               `json:"config_hash"`
	Memory        int64                `json:"memory_bytes"`
	EventsDropped int64                `json:"events_dropped"`
	WriteFailures int64                `json:"event_write_failures"`
	AccessBacklog int64                `json:"access_backlog_bytes"`
	StatsBacklog  int64                `json:"stats_backlog_bytes"`
	ArchiveUnread int64                `json:"archive_unread_bytes"`
	GeoBuilt      map[string]time.Time `json:"geo_built"`
	Edge          bool                 `json:"edge"`
	Fingerprint   string               `json:"fingerprint"`
	OriginError   *string              `json:"origin_error"`
	Edges         []engineEdge         `json:"edges"`
	Mounts        []engineMount        `json:"mounts"`
	Video         bool                 `json:"video"`       // the engine can pass video on
	Viewers       int64                `json:"viewers"`     // of video, on an edge server
	VideoError    *string              `json:"video_error"` // the port for encoders is not open
	Mbps          int64                `json:"mbps"`        // of the video service
}

// engineEdge is an edge server as the main server sees it.
type engineEdge struct {
	ID        string    `json:"id"`
	Online    bool      `json:"online"`
	Seen      time.Time `json:"seen,omitzero"`
	Listeners int64     `json:"listeners"`
}

// add counts the listeners of the same mount on another server.
func (m *engineMount) add(o engineMount) {
	m.Listeners += o.Listeners
	m.HLS += o.HLS
	m.Peak = max(m.Peak, m.Listeners)
	m.BytesOut += o.BytesOut
	m.Skipped += o.Skipped
}

type engineListener struct {
	Server  string    `json:"server"`
	ID      string    `json:"id"`
	Station string    `json:"station"`
	Mount   string    `json:"mount"`
	Kind    string    `json:"kind"`
	IP      string    `json:"ip,omitempty"`
	Agent   string    `json:"agent,omitempty"`
	Player  string    `json:"player"`
	Country string    `json:"country,omitempty"`
	City    string    `json:"city,omitempty"`
	ASN     uint      `json:"asn,omitempty"`
	ASOrg   string    `json:"as_org,omitempty"`
	Device  string    `json:"device"`
	Since   time.Time `json:"since"`
	Bytes   int64     `json:"bytes"`
	Skipped int64     `json:"skipped"`
}

func (c *engineClient) do(ctx context.Context, method, path string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, "http://engine"+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	r, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode >= 300 {
		var e struct{ Error string }
		b, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		if json.Unmarshal(b, &e) != nil || e.Error == "" {
			e.Error = r.Status
		}
		return &engineError{r.StatusCode, e.Error}
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(r.Body).Decode(out)
}

type engineError struct {
	Status int
	Msg    string
}

func (e *engineError) Error() string { return fmt.Sprintf("engine: %s", e.Msg) }

func (c *engineClient) status(ctx context.Context) (*engineStatus, error) {
	s := &engineStatus{}
	return s, c.do(ctx, "GET", "/v1/status", nil, s)
}

func (c *engineClient) listeners(ctx context.Context, station string) (l []engineListener, err error) {
	err = c.do(ctx, "GET", "/v1/listeners?station="+url.QueryEscape(station), nil, &l)
	return l, err
}
