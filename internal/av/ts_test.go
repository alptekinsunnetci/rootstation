package av

import (
	"bytes"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func transport(t *testing.T, flv []byte) []byte {
	name := filepath.Join(t.TempDir(), "a.flv")
	os.WriteFile(name, flv, 0o600)
	b, err := exec.Command("ffmpeg", "-v", "error", "-i", name, "-c", "copy", "-f", "mpegts", "-").Output()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestTransportStreamFFmpeg(t *testing.T) {
	t.Parallel()
	b := transport(t, encode(t, 6, x264...))
	run := func(b []byte, step int) (pictures, sounds int, ts *TS, file string) {
		ts = NewTS()
		l := NewLive()
		var out bytes.Buffer
		var early []*Packet
		l.Finished = func(s *Segment) {
			if out.Len() == 0 {
				out.Write(s.Head.Data)
			}
			for _, p := range s.Parts {
				out.Write(p.Data)
			}
		}
		for len(b) > 0 {
			n := min(step, len(b))
			if err := ts.Write(b[:n], func(p *Packet) error {
				if p.Video {
					pictures++
				} else {
					sounds++
				}
				if early = append(early, p); ts.Audio == nil { // the header needs both formats
					return nil
				}
				for _, p := range early {
					if err := l.Write(p, ts.Video, ts.Audio, time.Now()); err != nil {
						return err
					}
				}
				early = early[:0]
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			b = b[n:]
		}
		l.Break()
		file = filepath.Join(t.TempDir(), "a.mp4")
		os.WriteFile(file, out.Bytes(), 0o600)
		return
	}
	for _, step := range []int{1316, 188, 77, 100000} {
		p, s, ts, file := run(b, step)
		if p < 179 || p > 180 || s < 279 || ts.Lost != 0 || ts.Video.Width != 640 || ts.Audio.Rate != 48000 {
			t.Errorf("step %d: %d pictures, %d sounds, %d lost", step, p, s, ts.Lost)
		}
		if step == 1316 {
			if fp, fs, sec := probe(t, file); fp < 179 || fs < 275 || sec < 15.8 || sec > 16.2 {
				t.Error("the file:", fp, fs, sec) // the clock begins at 10 s
			}
		}
	}
	// With lost packets the damaged pictures are missing, and nothing else.
	var hurt []byte
	r := rand.New(rand.NewPCG(1, 2))
	lost := 0
	for i := 0; i+1316 <= len(b); i += 1316 {
		if i > 10*1316 && r.IntN(50) == 0 {
			lost++
			continue
		}
		hurt = append(hurt, b[i:i+1316]...)
	}
	if p, _, ts, _ := run(hurt, 1316); ts.Lost < lost/2 || p < 180-3*lost || p > 180 {
		t.Errorf("%d pictures left, %d of %d losses noticed", p, ts.Lost, lost)
	}
}

func FuzzTransportStream(f *testing.F) {
	if b, err := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=64x64:rate=5", "-f", "lavfi", "-i", "sine", "-t", "1", "-c:v", "libx264", "-c:a", "aac", "-f", "mpegts", "-").Output(); err == nil {
		f.Add(b[:min(len(b), 188*40)])
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		ts, l := NewTS(), NewLive()
		for i := 0; i < len(b); i += 188 {
			if ts.Write(b[i:min(i+188, len(b))], func(p *Packet) error { return l.Write(p, ts.Video, ts.Audio, time.Time{}) }) != nil {
				return
			}
		}
	})
}
