package stream

import (
	"errors"
	"slices"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
)

const (
	feedQueue    = 64               // chunks waiting for the encoder, about 32 s
	encoderGrace = 2 * time.Second  // how long a playlist waits for the encoder's version of a segment
	maxDrift     = 12 * time.Second // more than any start burst
)

// Rendition is a lower quality of an HLS stream, made by an encoder outside
// of this package. Its segments have the numbers, limits and timestamps of the
// main segments. Where the encoder has delivered nothing, the main segment
// takes its place, so a listener never notices that an encoder has stopped.
type Rendition struct {
	Kbps int

	h    *HLS // its lock guards everything here
	feed *Feed
	segs []*Segment
	// named is the newest segment a playlist has contained. It stays there,
	// because a playlist must never go back.
	named uint64
}

// Feed is one run of an encoder.
type Feed struct {
	In     chan []byte  // the main stream; closed when the feed has ended
	Format audio.Format // valid after the first chunk was received

	r       *Rendition
	started bool
	first   uint64 // first segment this run can deliver completely
	pos     time.Duration
	primed  bool
	cur     *Segment
	err     error
}

var (
	errFeedClosed   = errors.New("closed")
	ErrFeedReplaced = errors.New("format of the main stream changed")
	errFeedSlow     = errors.New("encoder cannot keep up")
	errFeedDrift    = errors.New("encoder lost its position in the stream")
)

// AddRendition makes a new quality known. It starts without an encoder.
func (h *HLS) AddRendition(kbps int) *Rendition {
	h.mu.Lock()
	defer h.mu.Unlock()
	r := &Rendition{Kbps: kbps, h: h}
	h.renditions = append(h.renditions, r)
	return r
}

// RemoveRendition ends the feed and forgets r.
func (h *HLS) RemoveRendition(r *Rendition) {
	h.mu.Lock()
	defer h.mu.Unlock()
	r.end(errFeedClosed)
	h.renditions = slices.DeleteFunc(h.renditions, func(x *Rendition) bool { return x == r })
}

// Open prepares a new run. Audio arrives from the start of the next segment.
func (r *Rendition) Open() *Feed {
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	r.end(errFeedClosed)
	r.feed = &Feed{In: make(chan []byte, feedQueue), r: r}
	return r.feed
}

// Close ends the run.
func (f *Feed) Close() {
	f.r.h.mu.Lock()
	defer f.r.h.mu.Unlock()
	if f.r.feed == f {
		f.r.end(errFeedClosed)
	}
}

// Err tells why the feed has ended.
func (f *Feed) Err() error {
	f.r.h.mu.Lock()
	defer f.r.h.mu.Unlock()
	return f.err
}

func (r *Rendition) end(err error) {
	if r.feed != nil {
		r.feed.err = err
		close(r.feed.In)
		r.feed = nil
	}
}

// feedChunk is called for every main chunk. first is set when it begins a
// segment. It never waits: an encoder that cannot keep up is cut off.
func (r *Rendition) feedChunk(c *Chunk, seq uint64, start time.Duration, first bool) {
	f := r.feed
	if f == nil {
		return
	}
	if !f.started {
		if !first {
			return
		}
		f.started, f.first, f.pos, f.Format = true, seq, start, c.Format
	}
	if c.Format != f.Format {
		r.end(ErrFeedReplaced)
		return
	}
	select {
	case f.In <- c.Data:
	default:
		r.end(errFeedSlow)
	}
}

// Write takes one encoded frame. The encoder must return as much audio as it
// was given, plus the one frame of delay that every encoder adds at the start.
func (f *Feed) Write(fr audio.Frame) error {
	h := f.r.h
	h.mu.Lock()
	defer h.mu.Unlock()
	if f.r.feed != f {
		return f.err
	}
	if !f.primed {
		f.primed = true
		return nil
	}
	dur := audio.Duration(fr.Samples, fr.Format.SampleRate)
	if h.pos-f.pos > maxDrift {
		f.r.end(errFeedDrift)
		return errFeedDrift
	}
	seq, title, ok := h.locate(f.pos + dur/2)
	if !ok {
		f.pos += dur
		return nil
	}
	if f.cur != nil && f.cur.Seq != seq {
		f.r.store(f.cur)
		f.cur = nil
	}
	if f.cur == nil {
		tag := segmentTag(f.pos, title)
		f.cur = &Segment{Seq: seq, Codec: fr.Format.Codec, Started: time.Now(), parts: [][]byte{tag}, size: int64(len(tag))}
	}
	// The parser reuses its buffer, so the frame is copied. Frames of about
	// half a second share one allocation.
	last := len(f.cur.parts) - 1
	if p := f.cur.parts[last]; last > 0 && len(p)+len(fr.Data) <= cap(p) {
		f.cur.parts[last] = append(p, fr.Data...)
	} else {
		f.cur.parts = append(f.cur.parts, append(make([]byte, 0, max(f.r.Kbps*1000/16, len(fr.Data))), fr.Data...))
	}
	f.cur.size += int64(len(fr.Data))
	f.cur.Dur += dur
	f.pos += dur
	return nil
}

// locate finds the main segment that plays at pos.
func (h *HLS) locate(pos time.Duration) (seq uint64, title *Title, ok bool) {
	for i, s := range h.segs {
		if pos < s.start+s.Dur {
			return s.Seq, s.title, i > 0 || pos >= s.start
		}
	}
	if h.cur != nil {
		return h.cur.Seq, h.cur.title, true
	}
	return h.next, nil, true
}

func (r *Rendition) store(s *Segment) {
	r.segs = append(r.segs, s)
	if len(r.segs) > hlsKept {
		r.segs = slices.Delete(r.segs, 0, 1)
	}
}

func (r *Rendition) find(seq uint64) *Segment {
	for _, s := range r.segs {
		if s.Seq == seq {
			return s
		}
	}
	return nil
}

// ready reports whether the playlist may name main segment s: the encoder's
// version is there, or there is no point in waiting for it.
func (r *Rendition) ready(s *Segment) bool {
	if s.Seq <= r.named || r.find(s.Seq) != nil || time.Since(s.finished) > encoderGrace {
		return true
	}
	if r.h.replica {
		return !r.running()
	}
	return r.feed == nil || !r.feed.started || s.Seq < r.feed.first
}

// Playlist is the main playlist without segments that are still being encoded.
func (r *Rendition) Playlist() Playlist {
	h := r.h
	h.mu.Lock()
	defer h.mu.Unlock()
	n := len(h.segs)
	for n > 0 && !r.ready(h.segs[n-1]) {
		n--
	}
	if n > 0 {
		r.named = max(r.named, h.segs[n-1].Seq)
	}
	from, main := max(n-hlsListed, 0), max(len(h.segs)-hlsListed, 0)
	p := Playlist{Discontinuity: h.discSeq}
	p.Segments = append(p.Segments, h.segs[from:n]...)
	for _, s := range h.segs[from:max(from, main)] {
		if s.Disc {
			p.Discontinuity--
		}
	}
	if len(r.segs) > 0 {
		p.Bandwidth = r.segs[len(r.segs)-1].bandwidth()
	}
	return p
}

// Segment returns the encoder's version of a segment, or else the main one.
func (r *Rendition) Segment(seq uint64) *Segment {
	r.h.mu.Lock()
	s := r.find(seq)
	r.h.mu.Unlock()
	if s == nil {
		return r.h.Segment(seq)
	}
	return s
}

// Running reports whether the encoder delivers. Only then is the quality
// offered to new listeners.
func (r *Rendition) Running() bool {
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	return r.running()
}

func (r *Rendition) running() bool {
	n := len(r.h.segs)
	return (r.feed != nil || r.h.replica) && n > 1 && (r.find(r.h.segs[n-1].Seq) != nil || r.find(r.h.segs[n-2].Seq) != nil)
}
