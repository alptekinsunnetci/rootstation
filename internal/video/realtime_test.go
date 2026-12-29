//go:build linux

package video

import (
	"bytes"
	"io"
	"net/http"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/rtp/codecs"
	"github.com/pion/webrtc/v4"

	"rootstation.com/broadcast-server/internal/config"
)

// browser is a viewer by WebRTC.
type browser struct {
	pc     *webrtc.PeerConnection
	place  string // of the session
	status int

	mu           sync.Mutex
	video, audio []*rtp.Packet
	first        time.Time
	lag          map[string]time.Duration // sender report: how far the time of the stream is behind now
}

func (r *rig) browse(change func(*http.Request)) *browser {
	r.t.Helper()
	var se webrtc.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	pc, err := webrtc.NewAPI(webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{})
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { pc.Close() })
	b := &browser{pc: pc, lag: map[string]time.Duration{}}
	pc.OnTrack(func(t *webrtc.TrackRemote, x *webrtc.RTPReceiver) {
		kind := t.Kind().String()
		go func() {
			for {
				list, _, err := x.ReadRTCP()
				if err != nil {
					return
				}
				for _, p := range list {
					if s, ok := p.(*rtcp.SenderReport); ok {
						at := time.Unix(int64(s.NTPTime>>32)-2208988800, int64((s.NTPTime&0xFFFFFFFF)*1e9>>32))
						b.mu.Lock()
						b.lag[kind] = time.Since(at)
						b.mu.Unlock()
					}
				}
			}
		}()
		for {
			p, _, err := t.ReadRTP()
			if err != nil {
				return
			}
			b.mu.Lock()
			if b.first.IsZero() {
				b.first = time.Now()
			}
			if kind == "video" {
				b.video = append(b.video, p)
			} else {
				b.audio = append(b.audio, p)
			}
			b.mu.Unlock()
		}
	})
	for _, k := range []webrtc.RTPCodecType{webrtc.RTPCodecTypeVideo, webrtc.RTPCodecTypeAudio} {
		if _, err := pc.AddTransceiverFromKind(k, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly}); err != nil {
			r.t.Fatal(err)
		}
	}
	offer, err := pc.CreateOffer(nil)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := pc.SetLocalDescription(offer); err != nil {
		r.t.Fatal(err)
	}
	req, _ := http.NewRequest("POST", r.base+"/tv1/whep", strings.NewReader(offer.SDP))
	req.Header.Set("Content-Type", "application/sdp")
	if change != nil {
		change(req)
	}
	a, err := r.client.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer a.Body.Close()
	answer, _ := io.ReadAll(a.Body)
	if b.status, b.place = a.StatusCode, a.Header.Get("Location"); b.status != 201 {
		return b
	}
	if err := pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: string(answer)}); err != nil {
		r.t.Fatal(err, string(answer))
	}
	return b
}

func (b *browser) counts() (video, audio int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.video), len(b.audio)
}

func TestWebRTCFFmpeg(t *testing.T) {
	r := start(t, snapshot(func(s *config.Snapshot) {
		s.Stations[0].Video.Realtime = true
		s.Stations[0].MaxListeners = 3
	}), withTranscoder(t, 1))
	if b := r.browse(nil); b.status != 409 {
		t.Fatal("off air", b.status)
	}
	enc := r.encode(r.url("tv1_" + testKey))
	r.wait("ready", func() bool { return r.s.station("tv1").instant.ready() })
	one := r.browse(nil)
	if one.status != 201 {
		t.Fatal(one.status)
	}
	two := r.browse(nil)
	r.wait("picture and sound", func() bool { v, a := one.counts(); return v > 300 && a > 200 })
	if s := r.status(); s.Listeners != 2 || s.Instant.Viewers != 2 || s.Instant.Problem != "" {
		t.Errorf("%+v %+v", s, s.Instant)
	}

	one.mu.Lock()
	for name, list := range map[string][]*rtp.Packet{"video": one.video, "audio": one.audio} {
		for i := 1; i < len(list); i++ {
			if d := list[i].SequenceNumber - list[i-1].SequenceNumber; d != 1 {
				t.Errorf("%s: step of %d at %d", name, d, i)
			}
			if d := list[i].Timestamp - list[i-1].Timestamp; name == "audio" && d != 960 || name == "video" && d != 0 && (d < 2700 || d > 3300) {
				t.Errorf("%s: time step of %d at %d", name, d, i)
			}
		}
	}
	t.Logf("behind the first sending of the picture: %v", one.lag)
	if d := one.lag["video"]; d < -50*time.Millisecond || d > 100*time.Millisecond {
		t.Error("time of the picture", d)
	}
	if d := one.lag["audio"]; d < -50*time.Millisecond || d > 600*time.Millisecond {
		t.Error("time of the sound", d)
	}
	// The pictures are complete and can be decoded.
	var h264 bytes.Buffer
	d := codecs.H264Packet{}
	pictures := 0
	for _, p := range one.video {
		b, err := d.Unmarshal(p.Payload)
		if err != nil {
			t.Fatal(err)
		}
		h264.Write(b)
		if p.Marker {
			pictures++
		}
	}
	one.mu.Unlock()
	cmd := exec.Command("ffmpeg", "-v", "error", "-xerror", "-f", "h264", "-i", "pipe:0", "-f", "framecrc", "-")
	cmd.Stdin = &h264
	var bad bytes.Buffer
	cmd.Stderr = &bad
	out, err := cmd.Output()
	if n := strings.Count(string(out), "\n0,"); err != nil || bad.Len() > 0 || n < pictures-2 {
		t.Errorf("%d of %d pictures decoded: %v %s", n, pictures, err, bad.String())
	}

	// Limits, kicking and the regular end are those of every viewer.
	three := r.browse(nil)
	if four := r.browse(nil); three.status != 201 || four.status != 503 {
		t.Error("limit", three.status, four.status)
	}
	req, _ := http.NewRequest("DELETE", r.base+one.place, nil)
	if a, err := r.client.Do(req); err != nil || a.StatusCode != 200 {
		t.Error("end", a, err)
	}
	r.wait("one is gone", func() bool { return r.status().Listeners == 2 })
	two.pc.Close()
	r.wait("two is gone", func() bool { return r.status().Listeners == 1 })
	n, _ := three.counts()
	r.wait("three goes on", func() bool { x, _ := three.counts(); return x > n+30 })
	r.s.kickViewer("tv1", r.s.viewerList("tv1")[0].ID)
	r.wait("three is gone", func() bool { return r.status().Instant.Viewers == 0 && r.status().Listeners == 0 })
	if r.status().BytesOut < 100_000 {
		t.Error("bytes", r.status().BytesOut)
	}

	// Wrong requests.
	if b := r.browse(func(q *http.Request) { q.Header.Set("Content-Type", "text/plain") }); b.status != 415 {
		t.Error("content type", b.status)
	}
	for _, x := range []string{"", "v=0", "nonsense", strings.Repeat("a=x\r\n", 5000)} {
		if b := r.browse(func(q *http.Request) { q.Body = io.NopCloser(strings.NewReader(x)); q.ContentLength = int64(len(x)) }); b.status != 406 {
			t.Error("offer", b.status)
		}
	}
	if s := r.status(); s.Listeners != 0 {
		t.Error("a refused offer counts as a viewer")
	}
	enc.stop()

	// B-frames cannot be shown by WebRTC. The panel says so.
	r.encode(r.url("tv1_"+testKey), "-c:v", "libx264", "-preset", "veryfast", "-bf", "2", "-b:v", "1M", "-g", "60", "-c:a", "aac")
	r.wait("B-frames noticed", func() bool { s := r.status(); return s.Instant != nil && s.Instant.Problem == "b_frames" })
	if b := r.browse(nil); b.status != 409 {
		t.Error("B-frames", b.status)
	}
}
