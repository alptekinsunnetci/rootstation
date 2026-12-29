// Package stream holds the audio of every mount in memory and decides which
// source (live, backup mount or backup file) feeds its listeners.
package stream

import (
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
)

// Chunk is a run of whole frames. It is immutable once published; Data may be
// shared between mounts, listeners and HLS segments.
type Chunk struct {
	Seq    uint64
	Data   []byte
	Dur    time.Duration
	Format audio.Format
	// Head is what a decoder needs before Data, unless it got the same one
	// before. It is nil for MP3 and AAC.
	Head  *audio.Head
	Title *Title
	// Disc marks the first chunk after the audio switched to another origin.
	Disc bool
	// HLS is the chunk's place in the HLS segments. The engine that receives
	// the source sets it; engines that relay the stream keep it.
	HLS SegPos
}

// SegPos places a chunk in an HLS segment.
type SegPos struct {
	Seq     uint64        `json:"s"` // segment number, 0 without HLS
	Index   int           `json:"i"` // chunks before it in the segment
	Last    bool          `json:"l,omitempty"`
	Pos     time.Duration `json:"p"` // stream position of the segment's start
	Started time.Time     `json:"t"`
}

// Ring is a single-writer, many-reader buffer of the latest chunks.
// Readers keep only a sequence number and never block the writer.
type Ring struct {
	slots []atomic.Pointer[Chunk]
	head  atomic.Uint64 // sequence number of the next chunk
	last  atomic.Int64  // time of the last Publish
	wake  atomic.Pointer[chan struct{}]
}

func NewRing(size int) *Ring {
	r := &Ring{slots: make([]atomic.Pointer[Chunk], max(size, 2))}
	ch := make(chan struct{})
	r.wake.Store(&ch)
	return r
}

// Publish appends c and wakes all waiting readers. Only one goroutine may publish at a time.
func (r *Ring) Publish(c *Chunk) {
	c.Seq = r.head.Load()
	r.slots[c.Seq%uint64(len(r.slots))].Store(c)
	r.head.Store(c.Seq + 1)
	r.last.Store(time.Now().UnixNano())
	ch := make(chan struct{})
	close(*r.wake.Swap(&ch))
}

// Quiet tells how long ago the last chunk was published.
func (r *Ring) Quiet() time.Duration { return time.Since(time.Unix(0, r.last.Load())) }

// Head is the sequence number the next published chunk will get.
func (r *Ring) Head() uint64 { return r.head.Load() }

// Get returns chunk seq. A nil chunk with lagged=true means it was already
// overwritten; nil with lagged=false means it is not published yet.
func (r *Ring) Get(seq uint64) (c *Chunk, lagged bool) {
	c = r.slots[seq%uint64(len(r.slots))].Load()
	switch {
	case c == nil || c.Seq < seq:
		return nil, false
	case c.Seq > seq:
		return nil, true
	}
	return c, false
}

// Wait returns a channel that closes at the next Publish. Fetch it first and
// then check Head again, otherwise a wake-up can be missed.
func (r *Ring) Wait() <-chan struct{} { return *r.wake.Load() }

// StartSeq returns the sequence number from which at least d of audio is
// available, or the oldest chunk if there is less.
func (r *Ring) StartSeq(d time.Duration) uint64 { return r.startSeq(d, 0) }

// Browsers read a stream in blocks of 32 KB. At a low bit rate a few seconds are
// not much more than one block, and the sound would stop until the next is full.
const (
	startBytes = 48 << 10
	maxStart   = 12 * time.Second
)

// ListenerSeq is StartSeq for somebody who begins to listen: it goes back
// further when d of audio is only a small amount of data.
func (r *Ring) ListenerSeq(d time.Duration) uint64 { return r.startSeq(d, startBytes) }

func (r *Ring) startSeq(d time.Duration, bytes int) uint64 {
	seq := r.Head()
	oldest := uint64(0)
	if n := uint64(len(r.slots)); seq > n {
		oldest = seq - n + 1
	}
	var have time.Duration
	size := 0
	for seq > oldest && (have < d || size < bytes && have < maxStart) {
		c, _ := r.Get(seq - 1)
		if c == nil {
			break
		}
		have += c.Dur
		size += len(c.Data)
		seq--
	}
	return seq
}
