package engine

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/media"
	"rootstation.com/broadcast-server/internal/stream"
)

// oggListener notes in which order it gets headers and pages.
type oggListener struct {
	resp *http.Response
	mu   sync.Mutex
	log  []string // titles, and "" for every page
	bad  int64
}

func listenOgg(t *testing.T, e *Engine) *oggListener {
	t.Helper()
	req, _ := http.NewRequest("GET", "http://"+e.Addr()+"/radyo1/canli", nil)
	req.Header.Set("Icy-MetaData", "1")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Body.Close() })
	if r.StatusCode != 200 || r.Header.Get("Content-Type") != "audio/ogg" || r.Header.Get("icy-metaint") != "" {
		t.Fatal(r.Status, r.Header)
	}
	l := &oggListener{resp: r}
	go func() {
		p := audio.NewParser(audio.Ogg)
		var head *audio.Head
		buf := make([]byte, 4096)
		for {
			n, err := r.Body.Read(buf)
			l.mu.Lock()
			p.Write(buf[:n], func(f audio.Frame) {
				if f.Head != head {
					head = f.Head
					l.log = append(l.log, head.Title)
				}
				l.log = append(l.log, "")
			})
			l.bad = p.Discarded()
			l.mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	return l
}

func (l *oggListener) titles() (out []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.log {
		if s != "" {
			out = append(out, s)
		}
	}
	return out
}

func oggSource(t *testing.T, e *Engine) net.Conn {
	t.Helper()
	c, line := connectSource(t, e, "SOURCE /radyo1/canli ICE/1.0\r\n"+basic(testPassword)+"Content-Type: application/ogg\r\n")
	if !strings.Contains(line, "200") {
		t.Fatal(line)
	}
	return c
}

func TestOggHeadersReachEveryListener(t *testing.T) {
	t.Parallel()
	c := startCluster(t, 1, func(s *config.Snapshot) { s.Cluster.MainServes, s.Cluster.Edges[0].Paused = true, true })
	src := oggSource(t, c.main)
	song := func(serial uint32, title string, pages int) {
		src.Write(audio.SynthOpusHead(serial, title))
		for n := range uint32(pages) {
			src.Write(audio.SynthOpusPage(serial, uint16(serial), n))
			time.Sleep(20 * time.Millisecond)
		}
	}
	song(1, "Barış Manço - Dönence", 30)
	waitFor(t, "stream on air", func() bool { p := c.main.lookup("/radyo1").Program(); return p != nil && p.Ring.Head() > 0 })
	near, far := listenOgg(t, c.main), listenOgg(t, c.edges[0])
	song(2, "Sezen Aksu - Kaçın Kurası", 60)
	late := listenOgg(t, c.edges[0])
	waitFor(t, "titles", func() bool { return len(near.titles()) == 2 && len(far.titles()) == 2 && len(late.titles()) > 0 })
	// A cable that breaks must not repeat the headers for those who stay.
	c.cable[0].plug(false)
	time.Sleep(100 * time.Millisecond)
	c.cable[0].plug(true)
	song(2, "Sezen Aksu - Kaçın Kurası", 60)
	if got := c.main.mountStatus(c.main.lookup("/radyo1")); got.Title != "Sezen Aksu - Kaçın Kurası" || got.Codec != "opus" || got.SampleRate != 48000 {
		t.Errorf("%+v", got)
	}
	for name, l := range map[string]*oggListener{"main": near, "edge": far, "late": late} {
		l.mu.Lock()
		if l.bad > 0 || len(l.log) == 0 || l.log[0] == "" {
			t.Errorf("%s: %d bad bytes, %d entries", name, l.bad, len(l.log))
		}
		l.mu.Unlock()
	}
	if got := near.titles(); !slices.Equal(got[:2], []string{"Barış Manço - Dönence", "Sezen Aksu - Kaçın Kurası"}) {
		t.Error(got)
	}
	if got := late.titles()[0]; got != "Sezen Aksu - Kaçın Kurası" && got != "Barış Manço - Dönence" {
		t.Error(got)
	}
}

// Pages that claim to last no time would escape all limits.
func TestTimelessPagesEndTheSource(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	src := oggSource(t, e)
	src.Write(audio.SynthOpusHead(1, "x"))
	page := audio.OggPage(1, 2, 0, false, make([]byte, 60000))
	m := e.lookup("/radyo1")
	waitFor(t, "source attached", func() bool { return m.Source() != nil })
	src.SetWriteDeadline(time.Now().Add(5 * time.Second))
	for range 200 {
		if _, err := src.Write(page); err != nil {
			break
		}
	}
	waitFor(t, "source refused", func() bool { return m.Source() == nil })
}

var dts = regexp.MustCompile(`(?m)^.*non monotonically increasing dts.*\n`)

// tones returns the main frequency of each second.
func tones(pcm []float64) (hz []int) {
	for sec := range slices.Chunk(pcm, 44100) {
		n := 0
		for i := 1; i < len(sec); i++ {
			if sec[i-1] < 0 && sec[i] >= 0 {
				n++
			}
		}
		if len(sec) == 44100 {
			hz = append(hz, int(math.Round(float64(n)/110)*110))
		}
	}
	return hz
}

// A real encoder's output with two songs, followed by the backup file, is
// decoded without a gap by one connection, and at the same time over HLS.
func TestFFmpegOggAndFLAC(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	for _, c := range []struct {
		name, mime string
		rate       int
		args       []string
	}{
		{"vorbis", "application/ogg", 44100, []string{"-c:a", "libvorbis", "-b:a", "128k", "-f", "ogg"}},
		{"opus", "audio/ogg", 48000, []string{"-c:a", "libopus", "-b:a", "96k", "-f", "ogg"}},
		{"ogg-flac", "application/ogg", 44100, []string{"-c:a", "flac", "-sample_fmt", "s16", "-f", "ogg"}},
		{"flac", "audio/flac", 44100, []string{"-c:a", "flac", "-sample_fmt", "s16", "-f", "flac"}},
		{"flac-24", "audio/x-flac", 96000, []string{"-c:a", "flac", "-sample_fmt", "s32", "-bits_per_raw_sample", "24", "-f", "flac"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, d := range []string{"uploads", "fallback"} {
				os.Mkdir(filepath.Join(dir, d), 0o700)
			}
			sine := func(hz, sec string, args ...string) []byte {
				b, err := exec.Command("ffmpeg", append(append([]string{"-loglevel", "error", "-f", "lavfi", "-i", "sine=frequency=" + hz + ":sample_rate=48000:duration=" + sec,
					"-metadata", "title=Tone " + hz}, args...), "pipe:1")...).Output()
				if err != nil {
					t.Fatal(err)
				}
				return b
			}
			os.WriteFile(filepath.Join(dir, "uploads", "u"), sine("1320", "3", "-f", "wav"), 0o600)
			res, err := media.New(dir, 1).Convert(t.Context(), media.Job{Source: "u", Target: "b", Codec: c.name, SampleRate: c.rate, Channels: 2, Bitrate: 128})
			if err != nil || res.Error != "" {
				t.Fatal(err, res.Error)
			}
			enc, socket, ln := mediaService(t)
			go enc.Serve(ln)
			s := baseSnapshot()
			s.Stations[0].Mounts[0].FallbackFile = "b"
			s.Stations[0].Mounts[0].Hold = 3
			e := startEngine(t, s, func(cfg *config.Engine) { cfg.EncoderSocket, cfg.FallbackDir = socket, filepath.Join(dir, "fallback") })
			format := append([]string{"-ar", strconv.Itoa(c.rate), "-ac", "2"}, c.args...)
			songs := [][]byte{sine("440", "10", format...), sine("880", "10", format...)}

			// The backup file is already playing; the encoder replaces it.
			conn, line := connectSource(t, e, "SOURCE /radyo1/canli ICE/1.0\r\n"+basic(testPassword)+"Content-Type: "+c.mime+"\r\n")
			if !strings.Contains(line, "200") {
				t.Fatal(line)
			}
			m := e.lookup("/radyo1")
			go func() {
				for _, b := range songs {
					tick := time.NewTicker(100 * time.Millisecond)
					for p := range slices.Chunk(b, len(b)/100+1) {
						conn.Write(p)
						<-tick.C
					}
				}
				conn.Close()
			}()
			waitFor(t, "live", func() bool { return m.State() == stream.Live })
			url := "http://" + e.Addr() + "/radyo1/canli"
			var wg sync.WaitGroup
			var direct, hls []float64
			var log bytes.Buffer
			wg.Go(func() {
				// Killed after a while: positions that begin again confuse its own limit.
				ctx, cancel := context.WithTimeout(t.Context(), 27*time.Second)
				defer cancel()
				cmd := exec.CommandContext(ctx, "ffmpeg", "-hide_banner", "-loglevel", "warning", "-i", url, "-ac", "1", "-ar", "44100", "-f", "s16le", "-")
				cmd.Stderr = &log
				b, _ := cmd.Output()
				for i := 0; i+1 < len(b); i += 2 {
					direct = append(direct, float64(int16(uint16(b[i])|uint16(b[i+1])<<8)))
				}
			})
			wg.Go(func() {
				for end := time.Now().Add(20 * time.Second); len(m.hls.Playlist().Segments) < 2 && time.Now().Before(end); {
					time.Sleep(100 * time.Millisecond)
				}
				hls = pcm(t, "-i", url+"/hls.m3u8", "-t", "10")
			})
			wg.Wait()
			got := slices.Compact(tones(direct))
			t.Logf("direct %v\nhls %v\n%s", tones(direct), tones(hls), dts.ReplaceAllString(log.String(), ""))
			for _, hz := range []int{440, 880, 1320} {
				if !slices.Contains(got, hz) {
					t.Errorf("%d Hz not heard", hz)
				}
			}
			if len(direct) < 22*44100 {
				t.Errorf("only %.1f s decoded", float64(len(direct))/44100)
			}
			if h := tones(hls); len(h) < 9 || !slices.Contains(h, 440) && !slices.Contains(h, 880) {
				t.Error("HLS", h)
			}
		})
	}
}

// Pages that claim to be shorter than they are must not get past the limit.
func TestBitrateLimitByTheClock(t *testing.T) {
	s := baseSnapshot()
	s.Stations[0].MaxBitrateKbps = 128
	e := startEngine(t, s, nil)
	c := dial(t, e)
	fmt.Fprintf(c, "SOURCE /radyo1/canli HTTP/1.0\r\nAuthorization: Basic %s\r\nContent-Type: audio/ogg\r\n\r\n", base64.StdEncoding.EncodeToString([]byte("source:"+testPassword)))
	c.Write(audio.SynthOpusHead(7, "x"))
	packet, sent := make([]byte, 60000), 0
	for i := 0; sent < 20<<20; i++ {
		c.SetWriteDeadline(time.Now().Add(5 * time.Second))
		n, err := c.Write(audio.OggPage(7, uint32(i+2), int64(i+1), false, packet))
		if sent += n; err != nil {
			return
		}
	}
	t.Fatal("still connected after", sent, "bytes")
}
