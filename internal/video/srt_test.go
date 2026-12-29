package video

import (
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/restream"
)

const testPass = "gizli-parola-1234567890"

func TestSRTFFmpeg(t *testing.T) {
	t.Parallel()
	settings := func(s *config.Snapshot) { s.Stations[0].Video.SRTPassphrase = testPass }
	r := start(t, snapshot(settings), nil)
	send := func(q string) *encoder {
		return r.encodeTo("mpegts", "srt://"+r.e.SRTAddr()+"?pkt_size=1316&"+q, "-c:v", "libx264", "-preset", "ultrafast", "-b:v", "1M", "-g", "60", "-bf", "2", "-c:a", "aac")
	}
	problem := func(code string) {
		t.Helper()
		r.wait(code, func() bool { p := r.status().Problem; return p != nil && p.Code == code })
	}
	send("streamid=tv1")
	problem("srt_open")
	send("streamid=tv1&passphrase=" + testPass + "x")
	problem("wrong_passphrase")

	x := send("streamid=tv1&passphrase=" + testPass)
	r.wait("the stream", func() bool { code, _ := r.get("/tv1/live.m3u8"); return code == 200 })
	st := r.status()
	if st.State != Live || st.Width != 640 || !st.Sound || !st.Encrypted || st.Protocol != "srt" || st.Line == nil || st.Line.Packets == 0 || st.Line.Lost != 0 {
		t.Errorf("%+v %+v", st, st.Line)
	}
	media := r.open("/tv1/live.m3u8")
	r.wait("four segments", func() bool { _, text := r.get(media); return strings.Count(text, "#EXTINF") >= 4 })
	out, err := exec.Command("ffmpeg", "-v", "warning", "-live_start_index", "0", "-t", "6", "-i", r.base+media, "-f", "null", "-").CombinedOutput()
	if err != nil || len(out) > 0 {
		t.Error("playing:", err, string(out))
	}
	// Another encoder takes over, now with the long form of the name.
	y := send("streamid=#!::r=tv1,m=publish&passphrase=" + testPass)
	select {
	case <-x.end:
	case <-time.After(10 * time.Second):
		y.cmd.Process.Kill()
		<-y.end
		t.Fatal("the first encoder still sends: ", y.out.String())
	}
	r.wait("the second one", func() bool { s := r.status(); return s.State == Live && s.Line != nil })
	y.stop()
	r.wait("the end", func() bool { return r.status().State == Hold })
	r.apply(snapshot(nil))
	send("streamid=tv1&passphrase=" + testPass)
	problem("srt_off")

	open := 0
	for _, a := range r.records("access") {
		if a["method"] == "SRT" && a["phase"] == "open" && a["reason"] == nil {
			open++
			if a["src_ip"] != "127.0.0.1" || a["dst_ip"] != "127.0.0.1" || a["station"] != "tv1" {
				t.Error(a)
			}
		}
	}
	if open != 2 {
		t.Error(open, "records")
	}
}

func TestStreamID(t *testing.T) {
	for in, want := range map[string]string{"tv1": "tv1", "TV1_secret": "tv1", "#!::r=tv1,m=publish": "tv1", "#!::m=publish,u=x": "", "": "", "/tv1/": "tv1"} {
		if got := streamID(in); got != want {
			t.Errorf("%q: %q", in, got)
		}
	}
}

// The stream of one station goes on to another one, as it would to any platform.
func TestTargetsFFmpeg(t *testing.T) {
	t.Parallel()
	dir, err := os.MkdirTemp("", "rf")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	strict := filepath.Join(dir, "strict")
	os.Mkdir(strict, 0o700)
	go (&restream.Server{Private: true, Max: 5}).ListenAndServe(filepath.Join(dir, restream.Socket))
	go (&restream.Server{Max: 5}).ListenAndServe(filepath.Join(strict, restream.Socket))

	address := ""
	settings := func(list ...config.VideoTarget) func(*config.Snapshot) {
		return func(s *config.Snapshot) {
			s.Stations = append(s.Stations, config.Station{ID: "tv2", Kind: config.KindVideo, Name: "Platform", SourcePasswordHash: testHash(), MaxBitrateKbps: 6000, Video: &config.Video{}})
			s.Stations[0].Video.Targets = list
		}
	}
	r := start(t, snapshot(settings()), func(c *Config) { c.ForwardDir, c.Hold = dir, 4*time.Second })
	address = "rtmp://" + r.e.VideoAddr() + "/live"
	good, bad := config.VideoTarget{ID: "a", URL: address, Key: "tv2_" + testKey}, config.VideoTarget{ID: "b", URL: address, Key: "tv2_falsch"}
	r.apply(snapshot(settings(good, bad)))
	target := func(id string) targetStatus {
		for _, x := range r.status().Targets {
			if x.ID == id {
				return x
			}
		}
		return targetStatus{}
	}
	other := func() stationStatus { return r.s.station("tv2").status() }

	x := r.encode(r.url("tv1_" + testKey))
	r.wait("the platform has the stream", func() bool { return other().State == Live && target("a").State == targetConnected })
	r.wait("the refusal", func() bool { return target("b").Problem == "refused" })
	if b := target("b"); !strings.Contains(b.Detail, "stream key is wrong") || b.State != targetWaiting {
		t.Errorf("%+v", b)
	}
	if s := other(); s.Width != 640 || !s.Sound || s.Encoder != "rootStation" {
		t.Errorf("%+v", s)
	}
	since := other().SourceFrom
	// A short interruption of the encoder does not end the connection.
	x.stop()
	r.wait("waiting", func() bool { return r.status().State == Hold })
	x = r.encode(r.url("tv1_"+testKey), "-c:v", "libx264", "-preset", "ultrafast", "-vf", "scale=320:180", "-b:v", "500k", "-g", "60", "-c:a", "aac")
	r.wait("the new picture", func() bool { return other().Width == 320 })
	if s := other(); !s.SourceFrom.Equal(since) {
		t.Errorf("connected again: %+v", s)
	}
	// A target that is taken out is left at once, the other one stays.
	r.apply(snapshot(settings(bad)))
	r.wait("the platform is left", func() bool { return other().State != Live })
	if n := len(r.status().Targets); n != 1 {
		t.Error(n, "targets")
	}
	// Nobody reaches a private network, unless the administrator allows it.
	r.s.cfg.ForwardDir = strict
	r.apply(snapshot(settings(config.VideoTarget{ID: "c", URL: address, Key: "tv2_" + testKey})))
	r.wait("the private address", func() bool { return target("c").Problem == "address" })
	x.stop()
	r.wait("the end", func() bool { return len(r.status().Targets) == 0 })
}

func TestPublic(t *testing.T) {
	for in, want := range map[string]bool{"8.8.8.8": true, "2a00:1450::1": true, "10.0.0.1": false, "127.0.0.1": false, "::1": false, "::ffff:10.0.0.1": false, "169.254.169.254": false,
		"100.64.1.1": false, "fd00::1": false, "fe80::1": false, "0.0.0.0": false, "224.0.0.1": false, "64:ff9b::a00:1": false, "255.255.255.255": false} {
		if restream.Public(netip.MustParseAddr(in)) != want {
			t.Error(in, "is wrong")
		}
	}
}
