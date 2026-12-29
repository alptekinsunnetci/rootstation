package engine

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/media"
)

// mediaService runs the live encoders inside the test.
func mediaService(t *testing.T) (*media.Encoders, string, net.Listener) {
	dir, err := os.MkdirTemp("", "enc") // the path of a unix socket must be short
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	path := filepath.Join(dir, "s")
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	enc := media.NewEncoders(4)
	return enc, path, ln
}

func renditionState(e *Engine, i int) string {
	return e.mountStatus(e.lookup("/radyo1/canli")).Renditions[i].State
}

func variants(master string) []string {
	return regexp.MustCompile(`(?m)^/.*$`).FindAllString(master, -1)
}

// Without the media service, or when it breaks, the station stays on the air.
func TestEncoderFailureKeepsMainQuality(t *testing.T) {
	t.Parallel()
	enc, socket, ln := mediaService(t)
	var broken atomic.Bool
	broken.Store(true)
	// The input itself is a valid output for this test.
	enc.Command = func(ctx context.Context, _ media.EncodeRequest) *exec.Cmd {
		if broken.Load() {
			return exec.CommandContext(ctx, "false")
		}
		return exec.CommandContext(ctx, "cat")
	}
	go enc.Serve(ln)
	s := baseSnapshot()
	s.Stations[0].Renditions = []int{48, 64}
	e := startEngine(t, s, func(c *config.Engine) { c.EncoderSocket = socket })
	p := func() *player {
		b := broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
		t.Cleanup(b.stop)
		return listen(t, e, "/radyo1/canli", audio.MP3, false)
	}()
	waitFor(t, "failure noticed", func() bool { return renditionState(e, 0) == "failed" && renditionState(e, 1) == "failed" })
	m := e.lookup("/radyo1/canli")
	for end := time.Now().Add(20 * time.Second); len(m.hls.Playlist().Segments) < 2 && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	base := "http://" + e.Addr()
	_, master, _ := get(t, base+"/radyo1/canli/hls.m3u8")
	if len(variants(master)) != 1 {
		t.Fatal("a broken quality must not be offered", master)
	}
	sid := master[strings.Index(master, "?s="):]
	sid = strings.TrimSpace(sid)
	status, list, _ := get(t, base+"/radyo1/canli/hls/48/media.m3u8"+sid) // a listener from before the failure
	seg := regexp.MustCompile(`(?m)^\d+\.mp3.*$`).FindString(list)
	if status != 200 || seg == "" {
		t.Fatal(status, list)
	}
	_, a, _ := get(t, base+"/radyo1/canli/hls/48/"+seg)
	_, b, _ := get(t, base+"/radyo1/canli/hls/"+seg)
	if a != b || len(a) < 50000 {
		t.Fatal("the main segment must take the place of the missing one")
	}
	broken.Store(false)
	waitFor(t, "recovery", func() bool { return renditionState(e, 0) == "running" })
	p.check(t) // no frame was lost during all of this

	s = baseSnapshot()
	if err := e.Apply(s); err != nil {
		t.Fatal(err)
	}
	if status, _, _ = get(t, base+"/radyo1/canli/hls/48/media.m3u8"+sid); status != 200 {
		t.Fatal("listeners of a removed quality must continue with the main one", status)
	}
}

func TestRenditionValidation(t *testing.T) {
	for _, bad := range [][]int{{33}, {48, 48}, {48, 64, 96, 128}} {
		s := baseSnapshot()
		s.Stations[0].Renditions = bad
		if s.Validate() == nil {
			t.Error("accepted", bad)
		}
	}
}

// pcm decodes with ffmpeg to mono samples at 44.1 kHz.
func pcm(t *testing.T, args ...string) []float64 {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ffmpeg", append(append([]string{"-hide_banner", "-loglevel", "error"}, args...), "-ac", "1", "-ar", "44100", "-f", "s16le", "-")...)
	var errOut bytes.Buffer
	cmd.Stderr = &errOut
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err, errOut.String())
	}
	out := make([]float64, len(b)/2)
	for i := range out {
		out[i] = float64(int16(binary.LittleEndian.Uint16(b[2*i:])))
	}
	return out
}

// offset finds the shift of b against a, in samples, by comparing loudness edges.
func offset(a, b []float64, most int) int {
	best, at := math.Inf(-1), 0
	n := min(len(a), len(b)) - 2*most
	for d := -most; d <= most; d += 4 {
		sum := 0.0
		for i := most; i < n; i += 3 {
			sum += a[i] * b[i+d]
		}
		if sum > best {
			best, at = sum, d
		}
	}
	return at
}

// The real encoder must deliver segments that a player can swap for the main ones.
func TestFFmpegRenditions(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	for _, c := range []struct{ name, encoder, format, mime string }{
		{"mp3", "libmp3lame", "mp3", "audio/mpeg"}, {"aac", "aac", "adts", "audio/aac"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			enc, socket, ln := mediaService(t)
			go enc.Serve(ln)
			s := baseSnapshot()
			s.Stations[0].Renditions = []int{48, 192}
			e := startEngine(t, s, func(c *config.Engine) { c.EncoderSocket = socket })
			// Noise bursts of changing length make positions recognisable.
			src := exec.Command("ffmpeg", "-loglevel", "error", "-re", "-f", "lavfi", "-i",
				"anoisesrc=r=44100:a=0.4:c=pink,volume='if(lt(mod(t*t*0.37+t,1),0.4),1,0)':eval=frame", "-ac", "2", "-c:a", c.encoder, "-b:a", "128k",
				"-f", c.format, "-content_type", c.mime, "icecast://source:"+testPassword+"@"+e.Addr()+"/radyo1/canli")
			if err := src.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { src.Process.Kill(); src.Wait() }()
			m := e.lookup("/radyo1/canli")
			x := m.rendition(48)
			end := time.Now().Add(45 * time.Second)
			for !x.r.Running() || len(x.r.Playlist().Segments) < 4 {
				if time.Now().After(end) {
					t.Fatalf("no extra quality: %+v", *x.status.Load())
				}
				time.Sleep(100 * time.Millisecond)
			}
			if st := m.rendition(192).status.Load().State; st != "not_needed" {
				t.Error("a quality above the main one must not be encoded:", st)
			}
			base := "http://" + e.Addr()
			_, master, _ := get(t, base+"/radyo1/canli/hls.m3u8")
			if v := variants(master); len(v) != 2 || !strings.Contains(v[1], "/hls/48/media.m3u8?s=") || strings.TrimPrefix(v[0], "/radyo1/canli/hls/") != strings.TrimPrefix(v[1], "/radyo1/canli/hls/48/") {
				t.Fatal(master)
			}
			dir := t.TempDir()
			if d := os.Getenv("KEEP"); d != "" {
				dir = d
			}
			var files [2][]string
			segs := x.r.Playlist().Segments
			compared := 0
			for _, sg := range segs[len(segs)-3:] {
				for i, get := range []hlsQuality{m.hls, x.r} {
					b, _ := io.ReadAll(get.Segment(sg.Seq).Reader())
					f := filepath.Join(dir, fmt.Sprint(i, "-", sg.Seq, ".", c.name))
					os.WriteFile(f, b, 0o600)
					files[i] = append(files[i], f)
				}
				compared++
			}
			main, low := pcm(t, "-i", "concat:"+strings.Join(files[0], "|")), pcm(t, "-i", "concat:"+strings.Join(files[1], "|"))
			d := offset(main, low, 4000)
			t.Logf("%d segments, lengths %d and %d samples, offset %d samples (%.1f ms)", compared, len(main), len(low), d, float64(d)/44.1)
			if abs := max(d, -d); abs > 441 || max(len(main)-len(low), len(low)-len(main)) > 3000 {
				t.Error("the qualities are not aligned")
			}
			out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-xerror", "-i", base+variants(master)[1], "-t", "10", "-f", "null", "-").CombinedOutput()
			if err != nil || strings.Contains(string(out), "rror") {
				t.Errorf("%v\n%s", err, out)
			}
			r, err := http.Get(base + variants(master)[1])
			if err == nil {
				b, _ := io.ReadAll(r.Body)
				r.Body.Close()
				if n := strings.Count(string(b), "#EXTINF"); n < 3 {
					t.Error("segments", n)
				}
			}
		})
	}
}

// A source that keeps changing its format must not start an encoder each time.
func TestEncoderRestartsSlowDown(t *testing.T) {
	t.Parallel()
	enc, socket, ln := mediaService(t)
	var starts atomic.Int32
	enc.Command = func(ctx context.Context, _ media.EncodeRequest) *exec.Cmd {
		starts.Add(1)
		return exec.CommandContext(ctx, "cat")
	}
	go enc.Serve(ln)
	s := baseSnapshot()
	s.Stations[0].Renditions = []int{48}
	e := startEngine(t, s, func(c *config.Engine) { c.EncoderSocket = socket })
	m := e.lookup("/radyo1/canli")
	for i, end := 0, time.Now().Add(8*time.Second); time.Now().Before(end); i++ {
		b := broadcast(t, e, "/radyo1/canli", []audio.Codec{audio.MP3, audio.AAC}[i%2], 1)
		time.Sleep(200 * time.Millisecond)
		b.stop()
		waitFor(t, "source gone", func() bool { return !e.mountStatus(m).Source })
	}
	if n := starts.Load(); n < 1 || n > 5 {
		t.Fatal("encoders started:", n)
	}
}
