package panel

import (
	"bufio"
	"bytes"
	"encoding/json"
	"image"
	"image/png"
	"io"
	"net/http"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/cluster"
	"rootstation.com/broadcast-server/internal/config"
)

// encode sends a test picture as OBS would, until the test ends.
func (e *env) encode(key string) *exec.Cmd {
	e.t.Helper()
	c := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25", "-f", "lavfi", "-i", "sine",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "25", "-b:v", "300k", "-c:a", "aac", "-f", "flv", "rtmp://"+e.engine.VideoAddr()+"/live/"+key)
	if err := c.Start(); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { c.Process.Kill(); c.Wait() })
	return c
}

func TestVideoStation(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	e := newEnv(t)
	e.withStats()
	a := e.setup()
	var over struct {
		Ready bool           `json:"video_ready"`
		Video map[string]any `json:"video"`
	}
	e.eventually("video is ready", func() bool { a.do("GET", "/overview", nil, 200, &over); return over.Ready && over.Video != nil })
	a.do("POST", "/stations", m{"id": "tv", "kind": "hologram"}, 400, nil)
	a.do("POST", "/stations", m{"id": "r1", "kind": "radio"}, 201, nil)
	var made struct {
		Key      string `json:"stream_key"`
		Password string `json:"source_password"`
	}
	a.do("POST", "/stations", m{"id": "tv", "name": "Deneme TV", "kind": "video"}, 201, &made)
	if !strings.HasPrefix(made.Key, "tv_") || made.Password != "" {
		t.Fatalf("%+v", made)
	}
	type view struct {
		station
		Connection connection
	}
	get := func(id string) (v view) { a.do("GET", "/stations/"+id, nil, 200, &v); return }
	if s := get("tv"); s.Kind != "video" || len(s.Mounts) != 0 || s.Video == nil || !s.Video.LowLatency || s.Quotas.MaxBitrateKbps != defaultVideoKbps || s.Connection.RTMPPort != 1935 {
		t.Fatalf("%+v", s)
	}
	if s := get("r1"); s.Kind != "radio" || s.Video != nil || s.Live != nil || len(s.Mounts) != 1 {
		t.Fatalf("%+v", s)
	}
	// What only a radio station has.
	a.do("POST", "/stations/tv/mounts", m{"name": "canli"}, 409, nil)
	a.do("GET", "/stations/tv/profile", nil, 404, nil)

	e.eventually("port for encoders open", func() bool { return e.engine.VideoAddr() != "" })
	e.eventually("station known to the video service", func() bool { s := get("tv"); return s.Live != nil && s.Live.State == "idle" })
	e.encode(made.Key)
	e.eventually("on air", func() bool {
		s := get("tv")
		return s.Live.State == "live" && s.Live.Width == 320 && s.Live.Protocol == "rtmp"
	})

	base := "http://" + e.engine.Addr()
	media := ""
	e.eventually("playlist", func() bool {
		r, err := http.Get(base + "/tv/live.m3u8")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		for sc := bufio.NewScanner(r.Body); r.StatusCode == 200 && sc.Scan(); {
			if l := sc.Text(); l != "" && l[0] != '#' {
				u, _ := r.Request.URL.Parse(l)
				media = u.String()
			}
		}
		return media != ""
	})
	var list []engineListener
	fetch := func() int {
		r, err := http.Get(media)
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		// The first segment that is listed, too, so that there is traffic.
		for sc := bufio.NewScanner(r.Body); sc.Scan(); {
			if l := sc.Text(); l != "" && l[0] != '#' {
				u, _ := r.Request.URL.Parse(l)
				if s, err := http.Get(u.String()); err == nil {
					io.Copy(io.Discard, s.Body)
					s.Body.Close()
				}
				break
			}
		}
		return r.StatusCode
	}
	e.eventually("viewer listed", func() bool { fetch(); a.do("GET", "/stations/tv/listeners", nil, 200, &list); return len(list) == 1 })
	if l := list[0]; l.Kind != "video" || l.IP != "" || l.Server != "srv1" || l.Mount != "video" {
		t.Fatalf("%+v", l)
	}
	if b := a.do("GET", "/stations/tv/listeners?ip=1", nil, 200, nil); !strings.Contains(b, "127.0.0.1") {
		t.Fatal(b)
	}
	e.eventually("viewer counted", func() bool { a.do("GET", "/overview", nil, 200, &over); return over.Video["listeners"] == float64(1) })
	a.do("DELETE", "/stations/tv/listeners/"+list[0].ID, nil, 204, nil)
	if n := fetch(); n != 403 {
		t.Fatal("a viewer who was sent away came back:", n)
	}

	// The records of the video service reach the same statistics.
	time.Sleep(700 * time.Millisecond)
	for range 2 {
		for _, n := range []string{"stats", "access"} {
			if err := e.panel.drain(t.Context(), e.panel.video, videoEdge, n); err != nil {
				t.Fatal(err)
			}
		}
	}
	if n := e.count(`SELECT count() AS n FROM sessions WHERE station = 'tv' AND kind = 'video' AND bytes > 0`); n != 1 {
		t.Fatal(n, "sessions")
	}
	if n := e.count(`SELECT count() AS n FROM access_log WHERE station = 'tv' AND bytes_sent > 0 AND reason = 'kicked'`); n != 1 {
		t.Fatal(n, "records of viewers")
	}
	if err := e.panel.recordLive(t.Context(), videoEdge, e.panel.videoLive.Load()); err != nil {
		t.Fatal(err)
	}
	e.eventually("traffic counted", func() bool {
		if st, err := e.panel.video.status(t.Context()); err != nil || e.panel.recordLive(t.Context(), videoEdge, st) != nil {
			return false
		}
		return get("tv").TrafficBytes > 0
	})

	// Smaller qualities and the video for interruptions.
	a.do("PUT", "/stations/tv/admin", m{"quotas": m{"max_mounts": 1, "max_bitrate_kbps": 8000}, "qualities": []int{123}}, 400, nil)
	a.do("PUT", "/stations/tv/admin", m{"quotas": m{"max_mounts": 1, "max_bitrate_kbps": 8000}, "qualities": []int{480, 360}}, 204, nil)
	var still bytes.Buffer
	png.Encode(&still, image.NewRGBA(image.Rect(0, 0, 64, 64)))
	backup := func(status string) func() bool {
		return func() bool {
			b := get("tv").Backup
			return b != nil && len(b.Variants) == 1 && b.Variants[0].Codec == "video" && b.Variants[0].Status == status
		}
	}
	a.do("PUT", "/stations/tv/backup-file?name=x.mp4", []byte("x"), 204, nil)
	e.eventually("damaged backup video refused", backup("error"))
	a.do("PUT", "/stations/tv/backup-file?name=x.png", still.Bytes(), 204, nil)
	e.eventually("backup video", backup("ready"))
	snap, err := e.panel.buildSnapshot(t.Context(), e.panel.db)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range snap.Stations {
		if s.ID == "tv" && (s.Video.Backup == "" || !slices.Equal(s.Video.Qualities, []int{480, 360})) {
			t.Fatalf("%+v", s.Video)
		}
	}

	// Recording is switched on during the broadcast.
	a.do("PUT", "/stations/tv/admin", m{"quotas": m{"max_mounts": 1, "max_bitrate_kbps": 8000}, "record_gb": 0}, 204, nil)
	record := m{"record": true, "publish": true, "keep_days": 7}
	a.do("PUT", "/stations/tv/recordings", record, 409, nil)
	a.do("PUT", "/stations/tv/admin", m{"quotas": m{"max_mounts": 1, "max_bitrate_kbps": 8000}, "record_gb": 2}, 204, nil)
	a.do("PUT", "/stations/tv/recordings", m{"record": true, "keep_days": -1}, 400, nil)
	a.do("PUT", "/stations/r1/recordings", record, 404, nil)
	a.do("PUT", "/stations/tv/recordings", record, 204, nil)
	if v := get("tv").Video; !v.Record || !v.Publish || v.KeepDays != 7 || v.RecordGB != 2 || !v.LowLatency {
		t.Fatalf("%+v", v)
	}
	var recs struct{ Recordings []recording }
	files := func() []recording { a.do("GET", "/stations/tv/recordings", nil, 200, &recs); return recs.Recordings }
	e.eventually("recording", func() bool { l := files(); return get("tv").Live.Recording && len(l) == 1 && l[0].Seconds > 11 })
	rec := "/stations/tv/recordings/" + recs.Recordings[0].ID
	a.do("DELETE", rec, nil, 409, nil)
	a.do("GET", rec+"/file", nil, 404, nil)
	record["record"] = false
	a.do("PUT", "/stations/tv/recordings", record, 204, nil)
	e.eventually("recording complete", func() bool { l := files(); return len(l) == 1 && l[0].Done })
	a.do("PATCH", rec, m{"title": "İlk yayın", "keep": true}, 200, nil)
	if l := files()[0]; l.Title != "İlk yayın" || !l.Keep || !l.Public || l.Link == "" {
		t.Fatalf("%+v", l)
	}
	if b := a.do("GET", rec+"/file", nil, 200, nil); int64(len(b)) != recs.Recordings[0].Bytes || b[4:8] != "ftyp" {
		t.Fatal(len(b), recs.Recordings[0].Bytes)
	}
	a.do("GET", "/stations/r1/recordings/"+recs.Recordings[0].ID+"/file", nil, 404, nil)
	a.do("DELETE", "/stations/tv/recordings/x", nil, 404, nil)
	a.do("DELETE", rec, nil, 204, nil)
	a.do("DELETE", rec, nil, 404, nil)

	// A new key ends the stream, and only the new one works.
	var next struct {
		Key string `json:"stream_key"`
	}
	a.do("POST", "/stations/tv/password", nil, 200, &next)
	if next.Key == made.Key || next.Key == "" {
		t.Fatal(next)
	}
	e.eventually("off air", func() bool { return !get("tv").Live.Source })
	e.encode(made.Key)
	e.eventually("old key refused", func() bool { p := get("tv").Live.Problem; return p != nil && p.Code == "wrong_key" })
	e.encode(next.Key)
	e.eventually("on air again", func() bool { return get("tv").Live.Source })
	a.do("DELETE", "/stations/tv/mounts/video/source", nil, 204, nil)

	in := m{"name": "TV", "metadata_charset": "windows-1254", "hls_enabled": true, "player_accent": "#e0457b", "player_background": "#16181d", "video": m{"low_latency": false, "realtime": true}}
	a.do("PUT", "/stations/tv", in, 204, nil)
	if s := get("tv"); s.Video.LowLatency || !s.Video.Realtime || s.Name != "TV" {
		t.Fatalf("%+v", s)
	}
	e.eventually("WebRTC in the live state", func() bool { l := get("tv").Live; return l != nil && l.WebRTC != nil })
	delete(in, "video")
	a.do("PUT", "/stations/tv", in, 204, nil)
	if v := get("tv").Video; v.LowLatency || !v.Realtime {
		t.Fatal("a missing setting was changed")
	}
	if v := get("tv").Video; v.KeepDays != 7 || v.RecordGB != 2 {
		t.Fatalf("other settings were changed: %+v", v)
	}
	a.do("PUT", "/stations/tv/admin", m{"quotas": m{"max_mounts": 1, "max_bitrate_kbps": 60_000}}, 400, nil)
	a.do("PUT", "/settings/limits", m{"value": m{"video_mbps": -1}}, 400, nil)
	a.do("PUT", "/settings/limits", m{"value": m{"video_mbps": 100, "max_viewers": 20}}, 204, nil)

	a.do("DELETE", "/stations/tv", nil, 204, nil)
	e.eventually("port closed", func() bool { return e.engine.VideoAddr() == "" })
	a.do("POST", "/stations", m{"id": "tv", "kind": "video"}, 409, nil)
}

// Each program gets only what it needs, and an older engine nothing that it would refuse.
func TestSnapshotParts(t *testing.T) {
	t.Parallel()
	all := &config.Snapshot{HomePage: "x", Limits: config.Limits{MaxViewers: 5, VideoMbps: 6, MaxListeners: 7}, Stations: []config.Station{
		{ID: "radyo", SourcePasswordHash: "geheim-r", Mounts: []config.Mount{{Name: "canli"}}},
		{ID: "tv", Kind: config.KindVideo, SourcePasswordHash: "geheim-v", Video: &config.Video{LowLatency: true}},
	}}
	text := func(s *config.Snapshot) string { b, _ := json.Marshal(s); return string(b) }
	before := text(all)
	check := func(name, got string, want, not []string) {
		for _, w := range want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: %s is missing in %s", name, w, got)
			}
		}
		for _, w := range not {
			if strings.Contains(got, w) {
				t.Errorf("%s: %s must not be in %s", name, w, got)
			}
		}
	}
	check("engine", text(engineSnapshot(all, true)), []string{"radyo", "geheim-r", `"tv"`, `"kind":"video"`}, []string{"geheim-v", "low_latency", "max_viewers"})
	check("older engine", text(engineSnapshot(all, false)), []string{"radyo", "geheim-r"}, []string{`"tv"`, "geheim-v", "max_viewers", "video_mbps", `"kind"`})
	check("video", text(videoSnapshot(all)), []string{`"tv"`, "geheim-v", "max_viewers", "video_mbps"}, []string{"radyo", "geheim-r", "home"})
	check("edge", text(edgeSnapshot(all, &server{ID: "k1"}, cluster.Peer{Address: "a:1"}, true)), []string{"radyo", `"tv"`, "video_mbps"}, []string{"geheim", "low_latency", "max_viewers"})
	check("older edge", text(edgeSnapshot(all, &server{ID: "k1"}, cluster.Peer{Address: "a:1"}, false)), []string{"radyo"}, []string{`"tv"`, "geheim", "video_mbps"})
	if text(all) != before {
		t.Error("the original was changed")
	}
}

func TestVideoNotInstalled(t *testing.T) {
	t.Parallel()
	s := &Server{}
	if err := s.videoReady(); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Fatal(err)
	}
	s.video = &engineClient{}
	s.live.Store(&engineStatus{})
	if err := s.videoReady(); err == nil || !strings.Contains(err.Error(), "updated first") {
		t.Fatal(err)
	}
}

// Passphrases and keys of other platforms reach only the video service.
func TestVideoSecrets(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.setup()
	e.eventually("video is ready", func() bool {
		var o struct {
			Ready bool `json:"video_ready"`
		}
		a.do("GET", "/overview", nil, 200, &o)
		return o.Ready
	})
	a.do("POST", "/stations", m{"id": "tv", "kind": "video"}, 201, nil)
	a.do("POST", "/stations", m{"id": "tv2", "kind": "video"}, 201, nil)
	a.do("POST", "/stations", m{"id": "r"}, 201, nil)
	video := func() *config.Video {
		s, err := e.panel.buildSnapshot(t.Context(), e.panel.db)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range s.Stations {
			if x.ID == "tv" {
				return x.Video
			}
		}
		return nil
	}
	var srt struct{ Passphrase string }
	a.do("POST", "/stations/r/srt", nil, 404, nil)
	a.do("POST", "/stations/tv/srt", nil, 200, &srt)
	if v := video(); len(srt.Passphrase) < 20 || v.SRTPassphrase != srt.Passphrase {
		t.Fatal(srt, v)
	}
	var made struct{ ID string }
	target := m{"name": "", "url": "rtmps://a.example.com/live2", "key": "geheim-1"}
	a.do("POST", "/stations/r/targets", target, 404, nil)
	a.do("POST", "/stations/tv/targets", m{"url": "https://a.example.com/x", "key": "k"}, 400, nil)
	a.do("POST", "/stations/tv/targets", m{"url": "rtmp://a.example.com/x/k"}, 400, nil) // a key in the address would be shown
	a.do("POST", "/stations/tv/targets", target, 201, &made)
	path := "/stations/tv/targets/" + made.ID
	body := a.do("GET", "/stations/tv", nil, 200, nil)
	if strings.Contains(body, "geheim") || strings.Contains(body, srt.Passphrase) || !strings.Contains(body, `"a.example.com"`) || !strings.Contains(body, `"srt":true`) {
		t.Fatal(body)
	}
	if v := video(); len(v.Targets) != 1 || v.Targets[0] != (config.VideoTarget{ID: made.ID, URL: "rtmps://a.example.com/live2", Key: "geheim-1"}) {
		t.Fatalf("%+v", v.Targets)
	}
	a.do("PUT", path, m{"name": "A", "url": "rtmps://b.example.com/live2"}, 400, nil) // would send the key to another server
	a.do("PUT", "/stations/tv2/targets/"+made.ID, m{"name": "A", "url": "rtmps://a.example.com/live2"}, 404, nil)
	a.do("PUT", path, m{"name": "A", "url": "rtmps://a.example.com/live2", "enabled": false}, 204, nil)
	if v := video(); len(v.Targets) != 0 {
		t.Fatalf("%+v", v.Targets)
	}
	a.do("PUT", path, m{"name": "A", "url": "rtmps://b.example.com/live2", "key": "geheim-2", "enabled": true}, 204, nil)
	if v := video(); len(v.Targets) != 1 || v.Targets[0].Key != "geheim-2" {
		t.Fatalf("%+v", v.Targets)
	}
	for range maxTargets - 1 {
		a.do("POST", "/stations/tv/targets", target, 201, nil)
	}
	a.do("POST", "/stations/tv/targets", target, 409, nil)
	a.do("DELETE", path, nil, 204, nil)
	a.do("DELETE", path, nil, 404, nil)
	a.do("DELETE", "/stations/tv/srt", nil, 204, nil)
	if video().SRTPassphrase != "" {
		t.Fatal("SRT is still on")
	}
	var stored string
	if err := e.panel.db.QueryRow(t.Context(), `SELECT string_agg(secret, ' ') FROM video_targets`).Scan(&stored); err != nil || stored == "" || strings.Contains(stored, "geheim") {
		t.Fatal(stored, err)
	}
	if b := a.do("GET", "/audit", nil, 200, nil); strings.Contains(b, "geheim") || !strings.Contains(b, "video_target_added") {
		t.Fatal("audit")
	}
}
