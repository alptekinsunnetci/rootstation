package stream

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
)

// File is a backup audio file. Only an index is kept in memory; the audio is
// read from disk while the file is on air.
type File struct {
	Path   string
	Format audio.Format
	head   *audio.Head
	loop   *audio.Head // head of the current round
	serial uint32
	f      *os.File
	chunks []fileChunk
}

type fileChunk struct {
	off int64
	n   int32
	dur time.Duration
}

// OpenFile scans path. The file must consist of frames of one format, without
// a container other than Ogg.
func OpenFile(path string, target time.Duration) (*File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	for _, codec := range []audio.Codec{audio.MP3, audio.AAC, audio.Ogg, audio.FLAC} {
		if _, err = f.Seek(0, io.SeekStart); err != nil {
			break
		}
		var out *File
		if out, err = indexFile(f, codec, target); err == nil {
			out.Path = path
			return out, nil
		}
	}
	f.Close()
	return nil, fmt.Errorf("%s: %w", path, err)
}

var errNoFrames = errors.New("not an MP3, AAC (ADTS), Ogg or FLAC file with a single format")

func indexFile(f *os.File, codec audio.Codec, target time.Duration) (*File, error) {
	out := &File{f: f}
	p := audio.NewParser(codec)
	buf := make([]byte, 64<<10)
	var read, frames int64
	var cur fileChunk
	var samples int
	mixed := false
	for {
		n, err := f.Read(buf)
		if n > 0 {
			p.WriteAt(buf[:n], func(fr audio.Frame, off int64) {
				if frames == 0 {
					out.Format, out.head = fr.Format, fr.Head
				} else if fr.Format != out.Format || fr.Head != out.head {
					mixed = true
				}
				frames++
				if samples > 0 && cur.off+int64(cur.n) != off { // junk between frames
					out.chunks = append(out.chunks, cur)
					samples = 0
				}
				if samples == 0 {
					cur = fileChunk{off: off}
				}
				cur.n += int32(len(fr.Data))
				samples += fr.Samples
				cur.dur = audio.Duration(samples, fr.Format.SampleRate)
				if cur.dur >= target {
					out.chunks = append(out.chunks, cur)
					samples = 0
				}
			})
			read += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, err
		}
		if frames == 0 && read > 1<<20 {
			return nil, errNoFrames
		}
	}
	if samples > 0 {
		out.chunks = append(out.chunks, cur)
	}
	// A wrong codec guess can still find a few accidental frames.
	if mixed || frames < 10 && codec != audio.Ogg || len(out.chunks) == 0 || p.Discarded() > read/10 {
		return nil, errNoFrames
	}
	return out, nil
}

func (f *File) Close() error { return f.f.Close() }

// Duration is the playing time of one loop.
func (f *File) Duration() (d time.Duration) {
	for _, c := range f.chunks {
		d += c.dur
	}
	return d
}

// chunk reads entry i, wrapping around at the end of the file. Each round of
// an Ogg file is a stream of its own, because its positions begin again.
func (f *File) chunk(i int) (*Chunk, error) {
	e := f.chunks[i%len(f.chunks)]
	b := make([]byte, e.n)
	if _, err := f.f.ReadAt(b, e.off); err != nil {
		return nil, err
	}
	if f.Format.Codec.InOgg() {
		if i%len(f.chunks) == 0 || f.loop == nil {
			f.serial = rand.Uint32()
			f.loop = &audio.Head{Data: bytes.Clone(f.head.Data), Title: f.head.Title}
			audio.Reserial(f.loop.Data, f.serial)
		}
		audio.Reserial(b, f.serial)
		return &Chunk{Data: b, Dur: e.dur, Format: f.Format, Head: f.loop}, nil
	}
	return &Chunk{Data: b, Dur: e.dur, Format: f.Format, Head: f.head}, nil
}
