package stream

import (
	"encoding/binary"
	"io"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
)

const (
	SegmentTarget = 6 * time.Second
	hlsListed     = 5 // segments in the playlist
	hlsKept       = 8 // segments still served to slower players
)

// Segment is one HLS media segment. It references published chunks, so HLS
// needs no copy of the audio.
type Segment struct {
	Seq     uint64
	Dur     time.Duration
	Disc    bool
	Codec   audio.Codec
	Started time.Time
	parts   [][]byte
	size    int64

	start    time.Duration // position in the stream
	finished time.Time
	title    *Title
}

func (s *Segment) Size() int64 { return s.size }

func (s *Segment) bandwidth() int { return int(float64(s.size) * 8 / max(s.Dur.Seconds(), 0.1)) }

// Reader returns an independent reader over the segment.
func (s *Segment) Reader() io.ReadSeeker { return &partsReader{seg: s} }

// HLS cuts the chunks of one mount into segments.
type HLS struct {
	mu      sync.Mutex
	segs    []*Segment
	cur     *Segment
	next    uint64
	discSeq uint64 // discontinuities that left the playlist window
	pos     time.Duration
	format  audio.Format
	cut     bool // the next segment does not continue the last one

	replica    bool // segments follow another engine
	renditions []*Rendition
}

// NewHLS numbers segments from the clock, so numbers keep growing after a restart.
// Counting seconds leaves room even if every segment is cut short.
func NewHLS() *HLS { return &HLS{next: uint64(time.Now().Unix())} }

// Reset forgets all audio, because the broadcast is over. Numbers go on.
func (h *HLS) Reset() {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.segs[max(len(h.segs)-hlsListed, 0):] {
		if s.Disc {
			h.discSeq++
		}
	}
	h.cut = h.cut || len(h.segs) > 0 || h.cur != nil
	h.segs, h.cur = nil, nil
	for _, r := range h.renditions {
		r.segs = nil
		if r.feed != nil && r.feed.started {
			r.end(ErrFeedReplaced)
		}
	}
}

// Add appends a published chunk.
func (h *HLS) Add(c *Chunk) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.replica {
		h.addReplica(c)
		return
	}
	disc := c.Disc || h.cut || h.format != c.Format && h.format != audio.Format{}
	c.Disc, h.cut = disc, false // relays need it, too
	h.format = c.Format
	if disc && h.cur != nil {
		h.finish()
	}
	first := h.cur == nil
	if first {
		tag := segmentTag(h.pos, c.Title)
		h.cur = &Segment{Seq: h.next, Disc: disc, Codec: c.Format.Codec, Started: time.Now(), parts: [][]byte{tag}, size: int64(len(tag)), start: h.pos, title: c.Title}
		h.next++
	}
	for _, r := range h.renditions {
		r.feedChunk(c, h.cur.Seq, h.pos, first)
	}
	c.HLS = SegPos{Seq: h.cur.Seq, Index: len(h.cur.parts) - 1, Pos: h.cur.start, Started: h.cur.Started}
	h.cur.parts = append(h.cur.parts, c.Data)
	h.cur.size += int64(len(c.Data))
	h.cur.Dur += c.Dur
	h.pos += c.Dur
	// Half a chunk of tolerance keeps every segment below 6.5 s, which must
	// round to the announced target duration.
	if h.cur.Dur+c.Dur/2 >= SegmentTarget {
		c.HLS.Last = true
		h.finish()
	}
}

func (h *HLS) finish() {
	h.segs = append(h.segs, h.cur)
	h.cur.finished = time.Now()
	h.cur = nil
	if n := len(h.segs) - hlsListed; n > 0 && h.segs[n-1].Disc {
		h.discSeq++
	}
	if len(h.segs) > hlsKept {
		copy(h.segs, h.segs[1:])
		h.segs[len(h.segs)-1] = nil
		h.segs = h.segs[:len(h.segs)-1]
	}
}

// Playlist is a consistent view of the current window.
type Playlist struct {
	Segments      []*Segment
	Discontinuity uint64
	Bandwidth     int
	Codec         audio.Codec // of the newest segment
}

func (h *HLS) Playlist() Playlist {
	h.mu.Lock()
	defer h.mu.Unlock()
	p := Playlist{Discontinuity: h.discSeq}
	p.Segments = append(p.Segments, h.segs[max(len(h.segs)-hlsListed, 0):]...)
	if n := len(h.segs); n > 0 {
		p.Bandwidth, p.Codec = h.segs[n-1].bandwidth(), h.segs[n-1].Codec
	}
	return p
}

// Segment returns segment seq while it is still kept.
func (h *HLS) Segment(seq uint64) *Segment {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, s := range h.segs {
		if s.Seq == seq {
			return s
		}
	}
	return nil
}

// segmentTag builds the ID3 tag that packed audio segments must start with:
// the media timestamp Apple requires, plus the song title.
func segmentTag(pos time.Duration, t *Title) []byte {
	const owner = "com.apple.streaming.transportStreamTimestamp\x00"
	ts := make([]byte, 8)
	binary.BigEndian.PutUint64(ts, uint64(pos.Microseconds()*9/100)&(1<<33-1))
	body := id3Frame("PRIV", append([]byte(owner), ts...))
	if t != nil && t.Text != "" {
		body = append(body, id3Frame("TIT2", append([]byte{3}, t.Text...))...)
	}
	return append(append([]byte("ID3\x04\x00\x00"), syncsafe(len(body))...), body...)
}

func id3Frame(id string, data []byte) []byte {
	return append(append(append([]byte(id), syncsafe(len(data))...), 0, 0), data...)
}

func syncsafe(n int) []byte {
	return []byte{byte(n >> 21 & 127), byte(n >> 14 & 127), byte(n >> 7 & 127), byte(n & 127)}
}

type partsReader struct {
	seg *Segment
	off int64
}

func (r *partsReader) Read(p []byte) (n int, err error) {
	skip := r.off
	for _, part := range r.seg.parts {
		if skip >= int64(len(part)) {
			skip -= int64(len(part))
			continue
		}
		c := copy(p[n:], part[skip:])
		skip = 0
		n += c
		if n == len(p) {
			break
		}
	}
	r.off += int64(n)
	if n == 0 && len(p) > 0 {
		return 0, io.EOF
	}
	return n, nil
}

func (r *partsReader) Seek(off int64, whence int) (int64, error) {
	switch whence {
	case io.SeekCurrent:
		off += r.off
	case io.SeekEnd:
		off += r.seg.size
	}
	r.off = max(off, 0)
	return r.off, nil
}
