package stream

import (
	"io"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
)

const testSPF = 1152

type renditionRig struct {
	t    *testing.T
	h    *HLS
	r    *Rendition
	ch   Chunker
	n    uint32
	seen uint64 // newest segment the extra playlist has named
}

func newRig(t *testing.T) *renditionRig {
	h := NewHLS()
	return &renditionRig{t: t, h: h, r: h.AddRendition(48), ch: Chunker{Target: 500 * time.Millisecond}}
}

func (g *renditionRig) push(seconds int, disc bool, each func()) {
	for range seconds * 44100 / testSPF {
		f := audio.Frame{Data: audio.SynthFrame(audio.MP3, 128, 1, g.n), Samples: testSPF, Format: audio.Format{Codec: audio.MP3, SampleRate: 44100, Channels: 2}}
		g.n++
		for _, c := range g.ch.Add(f) {
			if c == nil {
				continue
			}
			c.Disc, disc = disc, false
			g.h.Add(c)
			if each != nil {
				each()
			}
			g.checkPlaylist()
		}
	}
}

// checkPlaylist makes sure the extra playlist agrees with the main one and never goes back.
func (g *renditionRig) checkPlaylist() {
	g.t.Helper()
	p := g.r.Playlist()
	if len(p.Segments) == 0 {
		return
	}
	last := p.Segments[len(p.Segments)-1].Seq
	if last < g.seen {
		g.t.Fatalf("playlist went back from %d to %d", g.seen, last)
	}
	g.seen = last
}

// encoder returns what it gets, with other frame contents and one frame of delay.
type fakeEncoder struct {
	g       *renditionRig
	f       *Feed
	p       *audio.Parser
	primed  bool
	pending []audio.Frame
}

func (g *renditionRig) encoder() *fakeEncoder {
	return &fakeEncoder{g: g, f: g.r.Open(), p: audio.NewParser(audio.MP3)}
}

// run encodes everything that is waiting except the newest `keep` frames.
func (e *fakeEncoder) run(keep int) {
	for {
		select {
		case b, ok := <-e.f.In:
			if !ok {
				return
			}
			e.p.Write(b, func(f audio.Frame) {
				_, n, _ := audio.SynthInfo(audio.MP3, f.Data)
				f.Data = audio.SynthFrame(audio.MP3, 48, 2, n)
				e.pending = append(e.pending, f)
			})
			continue
		default:
		}
		break
	}
	if !e.primed && len(e.pending) > 0 {
		e.primed = true
		f := e.pending[0]
		f.Data = audio.SynthFrame(audio.MP3, 48, 2, 1<<31)
		e.f.Write(f)
	}
	for len(e.pending) > keep {
		e.f.Write(e.pending[0])
		e.pending = e.pending[1:]
	}
}

func frames(t *testing.T, s *Segment) (tag uint16, nums []uint32) {
	t.Helper()
	b, _ := io.ReadAll(s.Reader())
	if int64(len(b)) != s.Size() {
		t.Fatal("wrong size")
	}
	p := audio.NewParser(audio.MP3)
	p.Write(b, func(f audio.Frame) {
		var n uint32
		tag, n, _ = audio.SynthInfo(audio.MP3, f.Data)
		nums = append(nums, n)
	})
	return
}

func TestRenditionMatchesMain(t *testing.T) {
	for _, keep := range []int{0, 7, 45} { // frames of encoder delay
		g := newRig(t)
		g.push(9, false, nil) // the encoder starts in the middle of a segment
		e := g.encoder()
		g.push(40, false, func() { e.run(keep) })
		p, encoded := g.r.Playlist(), 0
		if len(p.Segments) != hlsListed {
			t.Fatal("segments", len(p.Segments))
		}
		for _, s := range p.Segments {
			_, want := frames(t, s)
			tag, got := frames(t, g.r.Segment(s.Seq))
			if tag == 2 {
				encoded++
			}
			// Both start with the same frame, or else a change of quality is audible.
			if len(got) != len(want) || got[0] != want[0] || got[len(got)-1] != want[len(want)-1] {
				t.Errorf("delay %d, segment %d: frames %d-%d instead of %d-%d", keep, s.Seq, got[0], got[len(got)-1], want[0], want[len(want)-1])
			}
			if string(g.r.Segment(s.Seq).parts[0]) != string(s.parts[0]) {
				t.Error("timestamps differ")
			}
		}
		if encoded != hlsListed || !g.r.Running() {
			t.Errorf("delay %d: %d of %d segments are encoded", keep, encoded, hlsListed)
		}
		if p.Bandwidth < 45000 || p.Bandwidth > 52000 {
			t.Error("bandwidth", p.Bandwidth)
		}
	}
}

func TestRenditionFallsBackToMain(t *testing.T) {
	g := newRig(t)
	e := g.encoder()
	g.push(26, false, func() { e.run(3) })
	if !g.r.Running() {
		t.Fatal("not running")
	}
	e.f.Close() // the encoder crashes
	g.push(14, false, nil)
	var tags []uint16
	for i, s := range g.r.Playlist().Segments {
		tag, nums := frames(t, g.r.Segment(s.Seq))
		tags = append(tags, tag)
		if _, want := frames(t, s); nums[0] != want[0] || i > 0 && tags[i] < tags[i-1] && tags[i] != 1 {
			t.Error("gap at the change")
		}
	}
	if g.r.Running() || tags[0] != 2 || tags[len(tags)-1] != 1 {
		t.Fatal("main segments must take over", tags)
	}
	e = g.encoder()
	g.push(20, false, func() { e.run(3) })
	if !g.r.Running() {
		t.Fatal("not running after the restart")
	}
}

func TestRenditionSlowEncoderIsCutOff(t *testing.T) {
	g := newRig(t)
	f := g.r.Open()
	g.push(60, false, nil) // nobody reads
	if f.Err() != errFeedSlow {
		t.Fatal(f.Err())
	}
	if n := len(g.r.Playlist().Segments); n != hlsListed {
		t.Fatal("playlist stopped", n)
	}
}

func TestRenditionDiscontinuitySequence(t *testing.T) {
	g := newRig(t)
	e := g.encoder()
	want := map[uint64]uint64{} // first segment -> number of earlier discontinuities
	check := func() {
		e.run(20)
		p := g.h.Playlist()
		if len(p.Segments) == hlsListed {
			want[p.Segments[0].Seq] = p.Discontinuity
		}
		if q := g.r.Playlist(); len(q.Segments) == hlsListed {
			if n, ok := want[q.Segments[0].Seq]; ok && n != q.Discontinuity {
				t.Fatalf("segment %d: %d instead of %d", q.Segments[0].Seq, q.Discontinuity, n)
			}
		}
	}
	for range 12 {
		g.push(7, true, check)
	}
	if g.h.Playlist().Discontinuity == 0 {
		t.Fatal("no discontinuity left the window")
	}
}
