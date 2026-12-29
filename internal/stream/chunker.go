package stream

import (
	"time"

	"rootstation.com/broadcast-server/internal/audio"
)

// maxChunk ends a chunk whose frames claim to last next to nothing.
const maxChunk = 512 << 10

// Chunker groups frames into chunks of about the target duration.
type Chunker struct {
	Target  time.Duration
	buf     []byte
	samples int
	format  audio.Format
	head    *audio.Head
	last    int
}

// Add copies f into the current chunk and returns the chunk when it is full.
// A new format or stream also ends the current chunk, so Add can return two.
func (c *Chunker) Add(f audio.Frame) (out [2]*Chunk) {
	i := 0
	if len(c.buf) > 0 && (f.Format != c.format || f.Head != c.head) {
		out[i] = c.Flush()
		i++
	}
	if len(c.buf) == 0 {
		c.format, c.head = f.Format, f.Head
		c.buf = make([]byte, 0, c.last+c.last/8+len(f.Data))
	}
	c.buf = append(c.buf, f.Data...)
	c.samples += f.Samples
	if audio.Duration(c.samples, c.format.SampleRate) >= c.Target || len(c.buf) > maxChunk {
		out[i] = c.Flush()
	}
	return out
}

// Flush returns what has been collected so far, or nil.
func (c *Chunker) Flush() *Chunk {
	if len(c.buf) == 0 {
		return nil
	}
	ch := &Chunk{Data: c.buf[:len(c.buf):len(c.buf)], Dur: audio.Duration(c.samples, c.format.SampleRate), Format: c.format, Head: c.head}
	c.last = len(c.buf)
	c.buf, c.samples = nil, 0
	return ch
}
