package stream

import (
	"bytes"
	"io"
	"math"
	"testing"
	"testing/iotest"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
)

func TestHLSSegments(t *testing.T) {
	h := NewHLS()
	title := NewTitle("Şarkı", "")
	n := uint32(0)
	add := func(disc bool) {
		c := synthChunk(1, n, 20)
		n += 20
		c.Title, c.Disc = title, disc
		h.Add(c)
	}
	for range 200 {
		add(false)
	}
	p := h.Playlist()
	if len(p.Segments) != hlsListed || p.Discontinuity != 0 || p.Bandwidth < 127000 || p.Bandwidth > 130000 {
		t.Fatalf("%+v", p)
	}
	next, first := uint32(0), true
	for i, s := range p.Segments {
		if i > 0 && s.Seq != p.Segments[i-1].Seq+1 {
			t.Fatal("sequence numbers not consecutive")
		}
		if math.Round(s.Dur.Seconds()) > SegmentTarget.Seconds() || s.Dur < 5*time.Second {
			t.Fatal("duration", s.Dur)
		}
		b, err := io.ReadAll(iotest.OneByteReader(s.Reader()))
		if err != nil || int64(len(b)) != s.Size() || !bytes.Contains(b[:200], []byte("Şarkı")) {
			t.Fatal(err, len(b), s.Size())
		}
		if err := iotest.TestReader(s.Reader(), b); err != nil {
			t.Fatal(err)
		}
		pr := audio.NewParser(audio.MP3)
		pr.Write(b, func(f audio.Frame) {
			_, k, _ := audio.SynthInfo(audio.MP3, f.Data)
			if !first && k != next {
				t.Fatalf("frame %d, want %d", k, next)
			}
			first, next = false, k+1
		})
	}
	if h.Segment(p.Segments[0].Seq) != p.Segments[0] || h.Segment(p.Segments[0].Seq-10) != nil {
		t.Fatal("segment lookup")
	}

	add(true)
	for range 100 {
		add(false)
	}
	if p = h.Playlist(); p.Discontinuity != 1 {
		t.Fatalf("discontinuity sequence %d", p.Discontinuity)
	}
}
