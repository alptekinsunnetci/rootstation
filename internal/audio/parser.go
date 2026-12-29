// Package audio splits encoded byte streams into parts that can be passed on:
// frames of MP3, AAC (ADTS) and FLAC, or pages of an Ogg stream.
package audio

import (
	"bytes"
	"strconv"
	"time"
)

// Codec identifies a supported audio codec.
type Codec uint8

const (
	MP3 Codec = iota + 1
	AAC
	Vorbis  // in Ogg
	Opus    // in Ogg
	OggFLAC // FLAC in Ogg
	FLAC
	Ogg // a container of unknown content, only as an argument of NewParser
)

func (c Codec) String() string {
	switch c {
	case MP3:
		return "mp3"
	case AAC:
		return "aac"
	case Vorbis:
		return "vorbis"
	case Opus:
		return "opus"
	case OggFLAC:
		return "ogg-flac"
	case FLAC:
		return "flac"
	case Ogg:
		return "ogg"
	}
	return "unknown"
}

// ContentType is the canonical MIME type of the codec.
func (c Codec) ContentType() string {
	switch {
	case c == AAC:
		return "audio/aac"
	case c == FLAC:
		return "audio/flac"
	case c.InOgg():
		return "audio/ogg"
	}
	return "audio/mpeg"
}

// InOgg reports whether the stream consists of Ogg pages. Those carry the song
// titles themselves, and each song may start a new stream with its own headers.
func (c Codec) InOgg() bool { return c == Vorbis || c == Opus || c == OggFLAC || c == Ogg }

// HLS reports whether HLS segments can be made of the frames as they are.
func (c Codec) HLS() bool { return c == MP3 || c == AAC }

// Format is what must match for two streams to be spliced without breaking players.
type Format struct {
	Codec      Codec
	SampleRate int
	Channels   int
	Bits       int `json:",omitempty"` // per sample, only for FLAC
}

// Name is the codec, for FLAC with more than 16 bits together with the bits.
// It is what an encoder needs to know besides sample rate and channels.
func (f Format) Name() string {
	if f.Codec == FLAC && f.Bits != 16 {
		return f.Codec.String() + "-" + strconv.Itoa(f.Bits)
	}
	return f.Codec.String()
}

// Head is what a decoder must get before the first frame. MP3 and AAC need
// nothing. It is immutable, and a new one means that a new stream begins.
type Head struct {
	Data  []byte
	Title string // song named in the headers
}

// Frame is one encoded frame or one Ogg page. Data aliases the parser's buffer
// and is only valid until the emit callback returns.
type Frame struct {
	Data    []byte
	Samples int
	Format  Format
	Head    *Head
}

// Duration converts a sample count at the given rate to time.
func Duration(samples, rate int) time.Duration {
	if rate <= 0 {
		return 0
	}
	return time.Duration(int64(samples) * int64(time.Second) / int64(rate))
}

type header struct {
	size    int
	samples int
	format  Format
}

// headerLen is enough for an MP3 header, an ADTS header and an ID3v2 header.
const headerLen = 10

// Parser turns arbitrary byte slices into whole frames or pages. It holds no
// more input than it needs to find the end of one.
type Parser struct{ splitter }

type splitter interface {
	// WriteAt consumes b and calls emit for every complete frame with its
	// offset in the stream.
	WriteAt(b []byte, emit func(f Frame, off int64))
	// Discarded is the number of bytes that belonged to no valid frame.
	Discarded() int64
}

// Write is WriteAt without the offsets.
func (p *Parser) Write(b []byte, emit func(Frame)) {
	p.WriteAt(b, func(f Frame, _ int64) { emit(f) })
}

func NewParser(c Codec) *Parser {
	switch {
	case c.InOgg():
		return &Parser{&oggParser{}}
	case c == FLAC:
		return &Parser{&flacParser{}}
	case c == AAC:
		return &Parser{&frameParser{codec: c, parse: parseADTS}}
	}
	return &Parser{&frameParser{codec: c, parse: parseMP3}}
}

type counter struct {
	discarded int64
	consumed  int64 // stream offset of the first byte in the buffer
}

func (c *counter) Discarded() int64 { return c.discarded }

// frameParser handles MP3 and ADTS, whose frames tell their size.
type frameParser struct {
	counter
	codec  Codec
	parse  func([]byte) (header, bool)
	buf    []byte
	skip   int
	synced bool
	format Format
}

func (p *frameParser) WriteAt(b []byte, emit func(f Frame, off int64)) {
	p.buf = append(p.buf, b...)
	pos := 0
	for {
		rest := p.buf[pos:]
		if p.skip > 0 {
			n := min(p.skip, len(rest))
			pos += n
			p.skip -= n
			if p.skip > 0 {
				break
			}
			continue
		}
		if len(rest) < headerLen {
			break
		}
		if n := id3Size(rest); n > 0 {
			p.skip = n
			continue
		}
		h, ok := p.parse(rest)
		if !ok {
			p.synced = false
			n := nextCandidate(rest)
			pos += n
			p.discarded += int64(n)
			continue
		}
		if p.synced && h.format != p.format {
			p.synced = false
		}
		need := h.size
		if !p.synced {
			need += headerLen
		}
		if len(rest) < need {
			break
		}
		if !p.synced {
			// A lone sync word may be payload. Trust it only if the next
			// header sits exactly where this one says it does.
			next, ok := p.parse(rest[h.size:])
			if !ok || next.format != h.format {
				pos++
				p.discarded++
				continue
			}
			p.synced = true
			p.format = h.format
		}
		data := rest[:h.size]
		pos += h.size
		if p.codec == MP3 && isInfoFrame(data, h) {
			continue
		}
		emit(Frame{Data: data, Samples: h.samples, Format: h.format}, p.consumed+int64(pos-h.size))
	}
	p.consumed += int64(pos)
	n := copy(p.buf, p.buf[pos:])
	p.buf = p.buf[:n]
}

// nextCandidate returns the offset of the next byte worth examining, at least 1.
func nextCandidate(b []byte) int {
	for i := 1; i < len(b); i++ {
		if b[i] == 0xFF || b[i] == 'I' {
			return i
		}
	}
	return len(b)
}

// id3Size returns the total size of an ID3v2 tag that starts at b, or 0.
func id3Size(b []byte) int {
	if b[0] != 'I' || b[1] != 'D' || b[2] != '3' || b[3] == 0xFF || b[4] == 0xFF {
		return 0
	}
	if (b[6]|b[7]|b[8]|b[9])&0x80 != 0 {
		return 0
	}
	n := 10 + (int(b[6])<<21 | int(b[7])<<14 | int(b[8])<<7 | int(b[9]))
	if b[5]&0x10 != 0 {
		n += 10
	}
	return n
}

var (
	mp3Bitrates1 = [16]int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 0}
	mp3Bitrates2 = [16]int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160, 0}
	mp3Rates     = [3]int{44100, 48000, 32000}
)

// parseMP3 reads an MPEG-1/2/2.5 Layer III header. Free-format is rejected.
func parseMP3(b []byte) (header, bool) {
	if b[0] != 0xFF || b[1]&0xE0 != 0xE0 {
		return header{}, false
	}
	version := b[1] >> 3 & 3 // 0: MPEG-2.5, 2: MPEG-2, 3: MPEG-1
	layer := b[1] >> 1 & 3   // 1: Layer III
	rateIdx := b[2] >> 2 & 3
	if version == 1 || layer != 1 || rateIdx == 3 || b[3]&3 == 2 {
		return header{}, false
	}
	var h header
	h.format = Format{Codec: MP3, SampleRate: mp3Rates[rateIdx], Channels: 2}
	if b[3]>>6 == 3 {
		h.format.Channels = 1
	}
	pad := int(b[2] >> 1 & 1)
	kbps := mp3Bitrates1[b[2]>>4]
	h.samples = 1152
	coef := 144000
	if version != 3 {
		kbps = mp3Bitrates2[b[2]>>4]
		h.samples = 576
		coef = 72000
		h.format.SampleRate /= 2
		if version == 0 {
			h.format.SampleRate /= 2
		}
	}
	if kbps == 0 {
		return header{}, false
	}
	h.size = coef*kbps/h.format.SampleRate + pad
	return h, true
}

// isInfoFrame reports a Xing/Info frame. It describes a file, not live audio,
// and would give listeners a wrong duration.
func isInfoFrame(b []byte, h header) bool {
	off := 4 + 32
	switch {
	case h.samples == 1152 && h.format.Channels == 1, h.samples == 576 && h.format.Channels == 2:
		off = 4 + 17
	case h.samples == 576:
		off = 4 + 9
	}
	if len(b) < off+4 {
		return false
	}
	tag := b[off : off+4]
	return bytes.Equal(tag, []byte("Xing")) || bytes.Equal(tag, []byte("Info"))
}

var adtsRates = [13]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// parseADTS reads an ADTS header.
func parseADTS(b []byte) (header, bool) {
	if b[0] != 0xFF || b[1]&0xF6 != 0xF0 {
		return header{}, false
	}
	rateIdx := int(b[2] >> 2 & 15)
	if rateIdx >= len(adtsRates) {
		return header{}, false
	}
	size := int(b[3]&3)<<11 | int(b[4])<<3 | int(b[5]>>5)
	minSize := 7
	if b[1]&1 == 0 {
		minSize = 9
	}
	if size <= minSize {
		return header{}, false
	}
	ch := int(b[2]&1)<<2 | int(b[3]>>6)
	if ch == 7 {
		ch = 8
	}
	return header{
		size:    size,
		samples: 1024 * (int(b[6]&3) + 1),
		format:  Format{Codec: AAC, SampleRate: adtsRates[rateIdx], Channels: ch},
	}, true
}
