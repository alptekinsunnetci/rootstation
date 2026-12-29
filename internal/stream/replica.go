package stream

import (
	"time"

	"rootstation.com/broadcast-server/internal/audio"
)

// In a cluster, one engine receives the source and others relay it. All of
// them offer the same HLS segments under the same numbers, so a listener can
// change to another engine without a gap.

// NewReplicaHLS cuts segments where the chunks say so.
func NewReplicaHLS() *HLS { return &HLS{replica: true} }

func (h *HLS) addReplica(c *Chunk) {
	p := c.HLS
	h.format = c.Format
	if h.cur != nil && (h.cur.Seq != p.Seq || len(h.cur.parts)-1 != p.Index) {
		if p.Index == 0 && p.Seq == h.cur.Seq+1 {
			h.finish() // ended early because the audio changed to another origin
		} else {
			h.cur = nil // chunks are missing
		}
	}
	if h.cur == nil {
		n := len(h.segs)
		if p.Seq == 0 || p.Index != 0 || n > 0 && p.Seq <= h.segs[n-1].Seq {
			return // HLS is off, or the segment came complete with Restore
		}
		h.cut = false
		if n > 0 && p.Seq != h.segs[n-1].Seq+1 {
			h.segs = nil // numbers in a playlist must not have gaps
		}
		tag := segmentTag(p.Pos, c.Title)
		h.cur = &Segment{Seq: p.Seq, Disc: c.Disc, Codec: c.Format.Codec, Started: p.Started, parts: [][]byte{tag}, size: int64(len(tag)), start: p.Pos, title: c.Title}
	}
	h.cur.parts = append(h.cur.parts, c.Data)
	h.cur.size += int64(len(c.Data))
	h.cur.Dur += c.Dur
	if p.Last {
		h.finish()
	}
}

// SegmentInfo describes a finished segment for another engine.
type SegmentInfo struct {
	Seq     uint64        `json:"seq"`
	Dur     time.Duration `json:"dur"`
	Disc    bool          `json:"disc,omitempty"`
	Codec   audio.Codec   `json:"codec"`
	Started time.Time     `json:"started"`
}

// Info and Body are what NewSegment needs to build the same segment.
func (s *Segment) Info() SegmentInfo {
	return SegmentInfo{Seq: s.Seq, Dur: s.Dur, Disc: s.Disc, Codec: s.Codec, Started: s.Started}
}

func (s *Segment) Body() []byte {
	b := make([]byte, 0, s.size)
	for _, p := range s.parts {
		b = append(b, p...)
	}
	return b
}

// NewSegment is a segment received from another engine.
func NewSegment(i SegmentInfo, body []byte) *Segment {
	return &Segment{Seq: i.Seq, Dur: i.Dur, Disc: i.Disc, Codec: i.Codec, Started: i.Started,
		parts: [][]byte{body}, size: int64(len(body)), finished: time.Now()}
}

// Restore replaces the finished segments by those of the other engine.
func (h *HLS) Restore(discontinuity uint64, segs []*Segment) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.segs, h.discSeq = segs, discontinuity
	if n := len(segs); n == 0 || h.cur != nil && h.cur.Seq <= segs[n-1].Seq {
		h.cur = nil
	}
}

// Since returns the finished segments after seq.
func (h *HLS) Since(seq uint64) (out []*Segment) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return since(h.segs, seq)
}

func since(segs []*Segment, seq uint64) (out []*Segment) {
	for _, s := range segs {
		if s.Seq > seq {
			out = append(out, s)
		}
	}
	return out
}

// Append adds the next segment of the other engine where the chunks cannot be
// used for HLS.
func (h *HLS) Append(s *Segment) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if n := len(h.segs); n > 0 && s.Seq != h.segs[n-1].Seq+1 {
		if s.Seq == h.segs[n-1].Seq {
			return
		}
		h.segs = nil // numbers in a playlist must not have gaps
	}
	h.cur = s
	h.finish()
}

// Put adds a segment that another engine's encoder made.
func (r *Rendition) Put(s *Segment) {
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	if n := len(r.segs); n > 0 && s.Seq < r.segs[n-1].Seq {
		r.segs = nil // the other engine was restarted
	}
	if r.find(s.Seq) == nil {
		r.store(s)
	}
}

// Since returns the encoded segments after seq.
func (r *Rendition) Since(seq uint64) []*Segment {
	r.h.mu.Lock()
	defer r.h.mu.Unlock()
	return since(r.segs, seq)
}

// RelayStart is everything another engine needs to join a stream.
type RelayStart struct {
	Program       *Program
	From          uint64 // first chunk to send
	Discontinuity uint64
	Segments      []*Segment
}

// Relay prepares sending the stream to another engine. If that engine already
// has the program up to chunk from, it continues there.
func (m *Mount) Relay(program string, from uint64) (r RelayStart, ok bool) {
	m.mu.Lock() // nothing is published meanwhile
	defer m.mu.Unlock()
	p := m.prog.Load()
	if p == nil || p.Ring.Head() == 0 {
		return r, false
	}
	r.Program = p
	var open uint64
	if h := m.opts.HLS; h != nil {
		h.mu.Lock()
		r.Discontinuity = h.discSeq
		r.Segments = append(r.Segments, h.segs...)
		if h.cur != nil {
			open = h.cur.Seq
		}
		h.mu.Unlock()
	}
	head := p.Ring.Head()
	if program == p.ID && from <= head {
		if c, lagged := p.Ring.Get(from); c != nil || !lagged {
			r.From = from
			return r, true
		}
	}
	r.From = p.Ring.StartSeq(m.opts.Burst)
	for r.From > 0 && open > 0 { // the open segment must be sent completely
		c, _ := p.Ring.Get(r.From - 1)
		if c == nil || c.HLS.Seq != open {
			break
		}
		r.From--
	}
	return r, true
}

// End closes the program because the other engine said so.
func (m *Mount) End(s *Source, reason string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.src == s {
		m.src = nil
		m.endProgram(reason)
	}
}
