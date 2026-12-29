package video

import (
	"context"
	"encoding/json"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/videolink"
)

func (r *rig) control(method, path, body string, out any) int {
	r.t.Helper()
	c := http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(r.run, videolink.ControlSocket))
	}}}
	q, _ := http.NewRequest(method, "http://video/v1"+path, strings.NewReader(body))
	a, err := c.Do(q)
	if err != nil {
		r.t.Fatal(err)
	}
	defer a.Body.Close()
	b, err := io.ReadAll(a.Body)
	if err != nil {
		r.t.Fatal(err)
	}
	switch x := out.(type) {
	case nil:
	case *[]byte:
		*x = b
	default:
		if err := json.Unmarshal(b, out); err != nil {
			r.t.Fatal(err, string(b))
		}
	}
	return a.StatusCode
}

type recordingList struct {
	Recordings []recording
	Bytes      int64
}

func recordSettings(change func(*config.Video)) *config.Snapshot {
	return snapshot(func(s *config.Snapshot) {
		v := s.Stations[0].Video
		v.Record, v.RecordGB, v.KeepDays = true, 1, 30
		if change != nil {
			change(v)
		}
	})
}

// check plays a file or an address to its end and returns its length and pictures.
func checkMedia(t *testing.T, src string) (seconds, begins float64, pictures int) {
	t.Helper()
	if out, err := exec.Command("ffmpeg", "-v", "warning", "-i", src, "-f", "null", "-").CombinedOutput(); err != nil || len(out) > 0 {
		t.Errorf("%s: %v %s", src, err, out)
	}
	out, err := exec.Command("ffprobe", "-v", "error", "-count_packets", "-select_streams", "v", "-show_entries", "format=duration,start_time:stream=nb_read_packets", "-of", "json", src).Output()
	if err != nil {
		t.Fatal(err)
	}
	var x struct {
		Streams []struct {
			N string `json:"nb_read_packets"`
		}
		Format struct {
			Duration string
			Start    string `json:"start_time"`
		}
	}
	json.Unmarshal(out, &x)
	seconds, _ = strconv.ParseFloat(x.Format.Duration, 64)
	begins, _ = strconv.ParseFloat(x.Format.Start, 64)
	pictures, _ = strconv.Atoi(x.Streams[0].N)
	return
}

func TestRecordFFmpeg(t *testing.T) {
	t.Parallel()
	r := start(t, recordSettings(nil), func(c *Config) { c.Hold = time.Second })
	x := r.encode(r.url("tv1_"+testKey), "-c:v", "libx264", "-preset", "ultrafast", "-b:v", "1M", "-g", "60", "-bf", "2", "-c:a", "aac")
	r.wait("the recording", func() bool { return r.status().Recording })
	list := recordingList{}
	r.control("GET", "/recordings/tv1", "", &list)
	if len(list.Recordings) != 1 || list.Recordings[0].Done {
		t.Fatalf("%+v", list)
	}
	id := list.Recordings[0].ID
	if code := r.control("DELETE", "/recordings/tv1/"+id, "", nil); code != 409 {
		t.Error("a running recording was deleted:", code)
	}
	time.Sleep(13 * time.Second)

	// What is on the disk now is what a sudden stop leaves behind.
	crash := t.TempDir()
	os.MkdirAll(filepath.Join(crash, "tv1"), 0o700)
	for _, ext := range []string{".json", ".idx", ".mp4"} {
		b, err := os.ReadFile(filepath.Join(r.s.library.dir, "tv1", id+ext))
		if err != nil {
			t.Fatal(err)
		}
		if ext == ".mp4" {
			b = b[:len(b)-1000]
		}
		if ext == ".idx" {
			b = append(b, 1, 2, 3)
		}
		os.WriteFile(filepath.Join(crash, "tv1", id+ext), b, 0o600)
	}
	again := openLibrary(crash)
	if l := again.of("tv1"); len(l) != 1 || !l[0].Done || l[0].Seconds < minRecording {
		t.Errorf("after a crash: %+v", l)
	} else if sec, _, _ := checkMedia(t, again.file(&l[0], ".mp4")); math.Abs(sec-l[0].Seconds) > 0.3 {
		t.Error("after a crash:", sec, l[0].Seconds)
	}

	x.stop()
	r.wait("the end", func() bool { r.control("GET", "/recordings/tv1", "", &list); return list.Recordings[0].Done })
	rec := list.Recordings[0]
	if rec.Seconds < 14 || rec.Width != 640 || rec.Bytes != list.Bytes || rec.Public || r.status().Recording {
		t.Errorf("%+v", rec)
	}
	var file []byte
	if code := r.control("GET", "/recordings/tv1/"+id+"/file", "", &file); code != 200 || int64(len(file)) != rec.Bytes {
		t.Error("download:", code, len(file), rec.Bytes)
	}
	name := filepath.Join(t.TempDir(), "x.mp4")
	os.WriteFile(name, file, 0o600)
	sec, begins, n := checkMedia(t, name)
	if math.Abs(sec-rec.Seconds) > 0.3 || begins > 0.2 || math.Abs(float64(n)/30-rec.Seconds) > 0.1 {
		t.Error("the file:", sec, begins, n, rec.Seconds)
	}
	// Jumping needs the table at the end.
	if out, err := exec.Command("ffmpeg", "-v", "warning", "-ss", "9", "-i", name, "-frames:v", "1", "-f", "null", "-").CombinedOutput(); err != nil || len(out) > 0 {
		t.Error("jump:", err, string(out))
	}

	// Only who knows the link can watch.
	master := "/tv1/rec/" + id + ".m3u8"
	for _, u := range []string{master, master + "?key=falsch", "/tv1/v/" + id, "/tv1/player?v=" + id, "/tv1/v/" + id + "?key="} {
		if code, _ := r.get(u); code != 404 {
			t.Error(u, code)
		}
	}
	if _, text := r.get("/tv1/recordings.json"); strings.TrimSpace(text) != "[]" {
		t.Error(text)
	}
	for _, u := range []string{"/tv1/v/" + id + "?key=" + rec.Link, "/tv1/player?v=" + id + "&key=" + rec.Link} {
		if code, text := r.get(u); code != 200 || !strings.Contains(text, `data-source="`+master+"?key="+rec.Link+`"`) {
			t.Error(u, code, text)
		}
	}
	media := r.open(master + "?key=" + rec.Link)
	code, text := r.get(media)
	if code != 200 || !strings.HasSuffix(strings.TrimSpace(text), "#EXT-X-ENDLIST") || strings.Count(text, "#EXTINF") != 3 {
		t.Error(code, text)
	}
	base := media[:strings.LastIndex(media, "/")+1]
	for _, f := range []string{"0-99.m4s", "0-0.m4s", "-1-2.m4s", "9999-1.m4s", "x.m4s", "9223372036854775807-1.m4s", "../" + id + ".json"} {
		if code, _ := r.get(base + f); code != 404 {
			t.Error(f, code)
		}
	}
	if code, _ := r.get(strings.Replace(base, rec.Link, "falsch", 1) + "init.mp4"); code != 404 {
		t.Error("with a wrong key:", code)
	}
	if sec, _, n := checkMedia(t, r.base+master+"?key="+rec.Link); math.Abs(sec-rec.Seconds) > 0.3 || math.Abs(float64(n)/30-rec.Seconds) > 0.1 {
		t.Error("by HLS:", sec, n, rec.Seconds)
	}
	if st := r.status(); st.Listeners != 0 || st.Watching < 2 || len(r.s.viewerList("tv1")) != st.Watching {
		t.Errorf("%+v", st)
	}

	// The station gives it a title and shows it.
	var changed recording
	if code := r.control("PATCH", "/recordings/tv1/"+id, `{"title":"İlk <b>yayın</b>","public":true,"keep":true}`, &changed); code != 200 || !changed.Public || !changed.Keep {
		t.Error(code, changed)
	}
	if _, text := r.get("/tv1"); !strings.Contains(text, "İlk &lt;b&gt;yayın&lt;/b&gt;") || !strings.Contains(text, `href="/tv1/v/`+id+`"`) {
		t.Error(text)
	}
	if code, _ := r.get("/tv1/v/" + id); code != 200 {
		t.Error(code)
	}
	time.Sleep(300 * time.Millisecond)
	for _, name := range []string{"access", "stats"} {
		raw, _ := json.Marshal(r.records(name))
		if strings.Contains(string(raw), rec.Link) {
			t.Error("the link of a recording is in", name)
		}
	}
	if code := r.control("DELETE", "/recordings/tv1/"+id, "", nil); code != 204 {
		t.Error(code)
	}
	if left, _ := os.ReadDir(filepath.Join(r.s.library.dir, "tv1")); len(left) != 0 {
		t.Error("files are left:", left)
	}
}

// put invents recordings of a station.
func put(t *testing.T, l *library, station string, list ...recording) {
	os.MkdirAll(filepath.Join(l.dir, station), 0o700)
	for i := range list {
		r := &list[i]
		r.Station, r.Done, r.Seconds = station, true, 60
		os.WriteFile(l.file(r, ".mp4"), nil, 0o600)
		if err := l.save(r); err != nil {
			t.Fatal(err)
		}
		l.list[station] = append(l.list[station], r)
	}
}

func ids(l *library, station string) string {
	s := ""
	for _, r := range l.of(station) {
		s += r.ID[len(r.ID)-1:]
	}
	return s
}

func TestLibrary(t *testing.T) {
	l := openLibrary(t.TempDir())
	now := time.Now()
	day := func(n int) time.Time { return now.AddDate(0, 0, -n) }
	id := func(s string) string { return "20261229-120000-0000000" + s }
	put(t, l, "tv", recording{ID: id("1"), Began: day(40), Bytes: 100, Keep: true}, recording{ID: id("2"), Began: day(35), Bytes: 100},
		recording{ID: id("3"), Began: day(10), Bytes: 100}, recording{ID: id("4"), Began: day(1), Bytes: 100})
	put(t, l, "old", recording{ID: id("5"), Began: day(1), Bytes: 1})
	know := map[string]*config.Video{"tv": {KeepDays: 30}}
	l.clean(know, now)
	if ids(l, "tv") != "431" || ids(l, "old") != "5" {
		t.Error(ids(l, "tv"), ids(l, "old"))
	}
	if !l.makeRoom("tv", 50, 260) || ids(l, "tv") != "41" {
		t.Error(ids(l, "tv"))
	}
	if n := l.kept("tv"); n != 100 {
		t.Error("kept", n)
	}
	if l.makeRoom("tv", 50, 90) || ids(l, "tv") != "1" { // one is kept
		t.Error(ids(l, "tv"))
	}
	// The station comes back within a week, then it is gone for good.
	l.clean(map[string]*config.Video{"tv": {}, "old": {}}, now.Add(6*24*time.Hour))
	l.clean(know, now.Add(6*24*time.Hour))
	if ids(l, "old") != "5" {
		t.Error("deleted too early")
	}
	l.clean(know, now.Add(8*24*time.Hour))
	if _, err := os.Stat(filepath.Join(l.dir, "old")); ids(l, "old") != "" || !os.IsNotExist(err) {
		t.Error("recordings of a deleted station are left", err)
	}
	if again := openLibrary(l.dir); ids(again, "tv") != "1" {
		t.Error(ids(again, "tv"))
	}
}
