//go:build linux

package video

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/transcode"
)

func withTranscoder(t *testing.T, places int) func(*Config) {
	dir, err := os.MkdirTemp("", "rt")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	go transcode.NewServer(places).ListenAndServe(filepath.Join(dir, transcode.Socket))
	return func(c *Config) { c.TranscodeDir, c.Retry = dir, 4*time.Second }
}

func ladderSettings(s *config.Snapshot) { s.Stations[0].Video.Qualities = []int{480, 360, 1080} }

var x264hd = []string{"-vf", "scale=1280:720", "-c:v", "libx264", "-preset", "ultrafast", "-b:v", "3M", "-g", "60", "-bf", "2", "-c:a", "aac"}

func TestQualitiesFFmpeg(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(ladderSettings), withTranscoder(t, 2))
	x := r.encode(r.url("tv1_"+testKey), x264hd...)
	st := r.s.station("tv1")
	r.wait("the qualities", func() bool { return fmt.Sprint(r.status().Qualities) == "[480 360]" })
	_, master := r.get("/tv1/live.m3u8")
	for _, want := range []string{"RESOLUTION=1280x720", "RESOLUTION=854x480", "RESOLUTION=640x360"} {
		if strings.Count(master, want) != 1 {
			t.Error(want, "in", master)
		}
	}
	r.wait("the picture", func() bool { code, _ := r.get("/tv1/live.jpg"); return code == 200 })
	if _, b := r.get("/tv1/live.jpg"); http.DetectContentType([]byte(b)) != "image/jpeg" {
		t.Error(len(b))
	}
	time.Sleep(3 * time.Second)

	// Segments of all qualities have the same numbers, times and lengths.
	main := st.live
	compared := 0
	for _, q := range st.ladder.ready() {
		for m := main.Last(); m != nil; m = main.Segment(m.Seq - 1) {
			s := q.live.Segment(m.Seq)
			if s == nil {
				continue
			}
			compared++
			if d := s.Dur - m.Dur; d > 200 || d < -200 || !s.Began.Equal(m.Began) || s.Disc != m.Disc {
				t.Errorf("%s: %d: %d and %d ticks, %v %v", q.name(), m.Seq, s.Dur, m.Dur, s.Began, m.Began)
			}
			a, b := m.Parts[0].Start(nil), s.Parts[0].Start(nil)
			if d := a - b; d > 9000 || d < -9000 {
				t.Errorf("%s: %d begins at %d and %d", q.name(), m.Seq, a, b)
			}
		}
	}
	if compared < 4 {
		t.Error("only", compared, "segments compared")
	}
	for _, u := range variantRE.FindAllString(master, -1) {
		out, err := exec.Command("ffmpeg", "-v", "warning", "-live_start_index", "0", "-t", "5", "-i", r.base+u, "-f", "null", "-").CombinedOutput()
		if err != nil || len(out) > 0 {
			t.Error(u, err, string(out))
		}
	}
	// The transcoder disappears: the stream goes on, without the qualities.
	exec.Command("pkill", "-f", "flags no_duration_filesize.*"+"pipe:4").Run()
	r.wait("the loss", func() bool { s := r.status(); return len(s.Qualities) == 0 && s.QualityProblem == "failed" })
	if s := r.status(); s.State != Live {
		t.Errorf("%+v", s)
	}
	small := variantRE.FindAllString(master, -1)[1]
	if code, _ := r.get(small); code != 404 {
		t.Error("an old playlist is still served:", code)
	}
	r.wait("the return", func() bool { return len(r.status().Qualities) == 2 })
	// Without the setting there is nothing left of them.
	r.apply(snapshot(nil))
	r.wait("one quality", func() bool { return len(r.status().Qualities) == 0 && r.status().QualityKbps == 0 })
	if code, _ := r.get(small); code != 404 {
		t.Error("the playlist of a quality that is switched off is still served:", code)
	}
	x.stop()
}

// backupVideo makes a file as the media service does.
func backupVideo(t *testing.T, name string) {
	out, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "color=c=red:size=320x180:rate=30", "-f", "lavfi", "-i", "anullsrc=r=48000:cl=stereo", "-t", "4",
		"-c:v", "libx264", "-preset", "ultrafast", "-pix_fmt", "yuv420p", "-g", "60", "-bf", "0", "-c:a", "aac", "-f", "flv", name).CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
}

func TestBackupVideoFFmpeg(t *testing.T) {
	t.Parallel()
	r := start(t, recordSettings(func(v *config.Video) { v.Backup = "b.flv" }), func(c *Config) { c.Hold = 4 * time.Second })
	backupVideo(t, filepath.Join(r.dir, "b.flv"))
	x := r.encode(r.url("tv1_" + testKey))
	r.wait("the stream", func() bool { _, _, ok := r.s.station("tv1").live.Ready(); return ok })
	media := r.open("/tv1/live.m3u8")
	time.Sleep(6 * time.Second)
	x.cmd.Process.Kill()
	r.wait("the backup video", func() bool { return r.status().State == Backup })
	if s := r.status(); s.Source {
		t.Errorf("%+v", s)
	}
	count := func() int { _, text := r.get(media); return strings.Count(text, "#EXT-X-MAP") }
	r.wait("another header", func() bool { return count() >= 2 })
	time.Sleep(6 * time.Second) // longer than the file
	x = r.encode(r.url("tv1_" + testKey))
	r.wait("the return", func() bool { return r.status().State == Live })
	r.wait("the third header", func() bool { return count() >= 3 })
	time.Sleep(8 * time.Second)
	_, text := r.get(media)
	if n := strings.Count(text, "#EXT-X-DISCONTINUITY\n"); n != 2 {
		t.Error(n, "discontinuities; the repeated file must not make any\n", text)
	}
	// The end is not a loss: no backup video.
	x.stop()
	r.wait("the end", func() bool { return r.status().State == Idle })

	// The recording is one, without the backup video.
	var list recordingList
	r.wait("the recording", func() bool {
		r.control("GET", "/recordings/tv1", "", &list)
		return len(list.Recordings) == 1 && list.Recordings[0].Done
	})
	rec := list.Recordings[0]
	name := r.s.library.file(&rec, ".mp4")
	sec, _, n := checkMedia(t, name)
	if rec.Seconds < 12 || sec-rec.Seconds > 0.5 || sec-rec.Seconds < -0.5 || float64(n)/30-rec.Seconds > 0.3 || float64(n)/30-rec.Seconds < -0.3 {
		t.Error(sec, n, rec.Seconds)
	}
	out, _ := exec.Command("ffprobe", "-v", "error", "-select_streams", "v", "-show_entries", "packet=pts_time", "-of", "json", name).Output()
	var p struct {
		Packets []struct {
			At json.Number `json:"pts_time"`
		}
	}
	json.Unmarshal(out, &p)
	last := 0.0
	for _, x := range p.Packets {
		at, _ := x.At.Float64()
		if at-last > 0.2 {
			t.Error("a gap in the recording from", last, "to", at)
		}
		last = max(last, at)
	}
}

func TestRequests(t *testing.T) {
	set := withTranscoder(t, 1)
	var c Config
	set(&c)
	path := filepath.Join(c.TranscodeDir, transcode.Socket)
	time.Sleep(50 * time.Millisecond)
	ok := transcode.Request{Name: "a", Outputs: []transcode.Output{{Height: 480, Kbps: 900}}}
	for _, bad := range []transcode.Request{{}, {Picture: 5}, {Outputs: []transcode.Output{{Height: 480, Kbps: 900}, {Height: 480, Kbps: 900}}}, {Outputs: []transcode.Output{{Height: 481, Kbps: 900}}}, {Outputs: []transcode.Output{{Height: 480}}}} {
		if x, err := transcode.Dial(path, bad); err == nil {
			t.Errorf("%+v", bad)
			x.Close()
		}
	}
	x, err := transcode.Dial(path, ok)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := transcode.Dial(path, ok); err == nil || !regexp.MustCompile("places").MatchString(err.Error()) {
		t.Error("more than allowed:", err)
	}
	x.Write(bytes.Repeat([]byte("junk"), 1000))
	x.CloseWrite()
	if _, _, err := x.Next(make([]byte, 64<<10)); err == nil {
		t.Error("an answer to junk")
	}
	x.Close()
}
