package audio

import (
	"bytes"
	"encoding/binary"
)

const (
	streamInfoLen = 34
	maxFLACBlock  = 16384 // samples per frame that FLAC allows for streaming
	minFLACFrame  = 9
)

var flacCRC8 = func() (t [256]byte) {
	for i := range t {
		r := byte(i)
		for range 8 {
			if r&0x80 != 0 {
				r = r<<1 ^ 0x07
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return t
}()

var flacCRC16 = func() (t [256]uint16) {
	for i := range t {
		r := uint16(i) << 8
		for range 8 {
			if r&0x8000 != 0 {
				r = r<<1 ^ 0x8005
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return t
}()

// streamInfo reads a STREAMINFO block including its block header.
func streamInfo(b []byte) (Format, bool) {
	if len(b) < 4+streamInfoLen || b[0]&0x7f != 0 {
		return Format{}, false
	}
	v := binary.BigEndian.Uint32(b[4+10:]) // rate 20 bits, channels-1 3 bits, bits-1 5 bits, ...
	f := Format{Codec: FLAC, SampleRate: int(v >> 12), Channels: int(v>>9&7) + 1, Bits: int(v>>4&31) + 1}
	return f, f.valid()
}

// flacHead is a stream header that fits every source of the same format. It
// promises nothing about block sizes, because the source may be replaced by
// another one while a decoder goes on.
func flacHead(f Format) []byte {
	b := append([]byte("fLaC"), 0x80, 0, 0, streamInfoLen)
	b = binary.BigEndian.AppendUint16(b, 16)
	b = binary.BigEndian.AppendUint16(b, maxFLACBlock)
	b = append(b, 0, 0, 0, 0, 0, 0) // frame sizes unknown
	b = binary.BigEndian.AppendUint32(b, uint32(f.SampleRate)<<12|uint32(f.Channels-1)<<9|uint32(f.Bits-1)<<4)
	return append(b, make([]byte, 4+16)...) // length and checksum unknown
}

// flacParser splits a native FLAC stream into frames. A frame does not tell
// its size; it ends where its checksum fits and another frame begins.
type flacParser struct {
	counter
	buf    []byte
	skip   int
	meta   bool // inside the metadata blocks
	format Format
	head   *Head
	title  string

	scan int    // bytes of the current frame that have been checked, 0 before its header
	crc  uint16 // of these bytes; 0 at the end of a frame
	cur  header // size is the most the frame can have
}

func (p *flacParser) WriteAt(b []byte, emit func(f Frame, off int64)) {
	p.buf = append(p.buf, b...)
	pos := 0
	drop := func(n int) {
		pos += n
		p.discarded += int64(n)
		p.scan = 0
	}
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
		if p.meta {
			if !p.block(rest) {
				break
			}
			continue
		}
		if len(rest) < flacHeaderLen {
			break
		}
		if p.scan == 0 {
			if bytes.HasPrefix(rest, flacMagic) {
				p.meta, p.skip, p.head, p.format, p.title = true, len(flacMagic), nil, Format{}, ""
				continue
			}
			h, ok := parseFLAC(rest, p.format)
			if !ok || p.head == nil {
				drop(nextFLAC(rest))
				continue
			}
			p.cur, p.crc = h, 0
		}
		i := p.scan
		for ; i+flacHeaderLen <= len(rest) && i <= p.cur.size; i++ {
			if p.crc == 0 && i >= minFLACFrame && p.boundary(rest[i:]) {
				break
			}
			p.crc = p.crc<<8 ^ flacCRC16[byte(p.crc>>8)^rest[i]]
		}
		if i > p.cur.size {
			drop(i) // all of it, or crafted data would be read again and again
			continue
		}
		if p.scan = i; i+flacHeaderLen > len(rest) {
			break
		}
		emit(Frame{Data: rest[:i], Samples: p.cur.samples, Format: p.format, Head: p.head}, p.consumed+int64(pos))
		pos += i
		p.scan = 0
	}
	if pos > 0 {
		p.consumed += int64(pos)
		p.buf = p.buf[:copy(p.buf, p.buf[pos:])]
	}
}

// boundary reports whether b can follow a complete frame.
func (p *flacParser) boundary(b []byte) bool {
	if bytes.HasPrefix(b, flacMagic) {
		return true
	}
	_, ok := parseFLAC(b, p.format)
	return ok
}

// block handles one metadata block. It reports false to wait for more bytes.
func (p *flacParser) block(b []byte) bool {
	if len(b) < 4 {
		return false
	}
	size := 4 + int(b[1])<<16 + int(b[2])<<8 + int(b[3])
	typ, last := b[0]&0x7f, b[0]&0x80 != 0
	if typ == 0 && size == 4+streamInfoLen || typ == 4 && size <= maxHead {
		if len(b) < size {
			return false
		}
		if typ == 4 {
			p.title = commentTitle(b[4:size])
		} else if f, ok := streamInfo(b[:size]); ok {
			p.format = f
		}
	}
	p.skip = size
	if last {
		p.meta = false
		if p.format.valid() {
			p.head = &Head{Data: flacHead(p.format), Title: p.title}
		}
	}
	return true
}

var flacMagic = []byte("fLaC")

func nextFLAC(b []byte) int {
	for i := 1; i < len(b); i++ {
		if b[i] == 0xFF || b[i] == 'f' {
			return i
		}
	}
	return len(b)
}

const flacHeaderLen = 16 // the longest frame header

var flacRates = [12]int{0, 88200, 176400, 192000, 8000, 16000, 22050, 24000, 32000, 44100, 48000, 96000}
var flacBits = [8]int{0, 8, 12, -1, 16, 20, 24, 32}

// parseFLAC reads a frame header, which must fit the stream's format. The size
// it returns is only an upper limit.
func parseFLAC(b []byte, want Format) (header, bool) {
	if b[0] != 0xFF || b[1]&0xFE != 0xF8 || b[3]&1 != 0 {
		return header{}, false
	}
	n := 4
	switch c := b[4]; { // frame or sample number, coded like UTF-8
	case c < 0x80:
		n++
	case c < 0xC0 || c == 0xFF:
		return header{}, false
	default:
		for ; c&0x80 != 0; c <<= 1 {
			n++
		}
	}
	h := header{format: want}
	switch c := int(b[2] >> 4); {
	case c == 0:
		return header{}, false
	case c == 1:
		h.samples = 192
	case c <= 5:
		h.samples = 576 << (c - 2)
	case c == 6:
		h.samples = int(b[n]) + 1
		n++
	case c == 7:
		h.samples = int(binary.BigEndian.Uint16(b[n:])) + 1
		n += 2
	default:
		h.samples = 256 << (c - 8)
	}
	rate := 0
	switch c := int(b[2] & 15); {
	case c < 12:
		rate = flacRates[c]
	case c == 12:
		rate = int(b[n]) * 1000
		n++
	case c == 15:
		return header{}, false
	default:
		rate = int(binary.BigEndian.Uint16(b[n:]))
		if c == 14 {
			rate *= 10
		}
		n += 2
	}
	ch := int(b[3]>>4) + 1
	if ch > 8 {
		if ch > 11 {
			return header{}, false
		}
		ch = 2
	}
	bits := flacBits[b[3]>>1&7]
	if ch != want.Channels || rate != 0 && rate != want.SampleRate || bits != 0 && bits != want.Bits || h.samples > maxFLACBlock {
		return header{}, false
	}
	var crc byte
	for _, x := range b[:n] {
		crc = flacCRC8[crc^x]
	}
	if crc != b[n] {
		return header{}, false
	}
	h.size = h.samples*ch*(want.Bits+1)/8 + 64*ch // stored without compression
	return h, true
}
