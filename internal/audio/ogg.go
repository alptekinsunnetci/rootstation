package audio

import (
	"bytes"
	"encoding/binary"
	"slices"
	"strings"
)

// Ogg is what a content type such as audio/ogg says: the container, but not
// the codec. The parser finds out and reports Vorbis, Opus or OggFLAC.

const (
	pageHeader  = 27
	maxHead     = 512 << 10 // header packets of one stream, including cover pictures
	maxPageGap  = 60        // seconds one page may claim to last
	flagCont    = 1
	flagBOS     = 2
	flagEOS     = 4
	maxChannels = 8
	maxRate     = 192000
)

var oggCapture = []byte("OggS")

// oggCRC is a table for the polynomial of Ogg, most significant bit first,
// which hash/crc32 does not offer.
var oggCRC = func() (t [256]uint32) {
	for i := range t {
		r := uint32(i) << 24
		for range 8 {
			if r&(1<<31) != 0 {
				r = r<<1 ^ 0x04c11db7
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return t
}()

// pageCRC is the checksum of a page whose checksum field counts as zero.
func pageCRC(page []byte) uint32 {
	var c uint32
	for i, b := range page {
		if i >= 22 && i < 26 {
			b = 0
		}
		c = c<<8 ^ oggCRC[byte(c>>24)^b]
	}
	return c
}

// pageSize returns the size of the page at the start of b, or 0 if more bytes
// are needed to tell. It does not look at the content.
func pageSize(b []byte) int {
	if len(b) < pageHeader || len(b) < pageHeader+int(b[26]) {
		return 0
	}
	n := pageHeader + int(b[26])
	for _, s := range b[pageHeader:n] {
		n += int(s)
	}
	return n
}

// Reserial gives all pages in b, which must be whole and valid, another serial
// number. A decoder takes them for a new stream when they follow new headers.
func Reserial(b []byte, serial uint32) {
	for len(b) > 0 {
		n := pageSize(b)
		if n == 0 || n > len(b) {
			return
		}
		binary.LittleEndian.PutUint32(b[14:], serial)
		binary.LittleEndian.PutUint32(b[22:], pageCRC(b[:n]))
		b = b[n:]
	}
}

// oggParser splits an Ogg stream into pages. Several streams after another
// ("chained", usually one per song) are followed; of streams side by side only
// the first one with a known audio codec is kept.
type oggParser struct {
	counter
	buf    []byte
	active bool
	serial uint32
	codec  Codec
	format Format

	head    *Head // complete headers, nil while they are collected
	pages   []byte
	packet  []byte
	packets int
	title   string

	granule int64 // of the last page, -1 at the start
}

func (p *oggParser) WriteAt(b []byte, emit func(f Frame, off int64)) {
	p.buf = append(p.buf, b...)
	pos := 0
	for {
		rest := p.buf[pos:]
		if len(rest) < len(oggCapture) {
			break
		}
		if !bytes.HasPrefix(rest, oggCapture) {
			n := bytes.Index(rest, oggCapture)
			if n < 0 {
				n = len(rest) - len(oggCapture) + 1
			}
			pos += n
			p.discarded += int64(n)
			continue
		}
		n := pageSize(rest)
		if n == 0 || len(rest) < n {
			break
		}
		if page := rest[:n]; page[4] == 0 && binary.LittleEndian.Uint32(page[22:]) == pageCRC(page) {
			pos += n
			if f, ok := p.page(page); ok {
				emit(f, p.consumed+int64(pos-n))
			}
		} else {
			pos += n // all that was read for the checksum, or crafted data would be read again and again
			p.discarded += int64(n)
		}
	}
	if pos > 0 {
		p.consumed += int64(pos)
		p.buf = p.buf[:copy(p.buf, p.buf[pos:])]
	}
}

// page handles one valid page and returns it if it holds audio.
func (p *oggParser) page(page []byte) (Frame, bool) {
	flags, serial := page[5], binary.LittleEndian.Uint32(page[14:])
	segs := page[pageHeader : pageHeader+int(page[26])]
	body := page[pageHeader+len(segs):]
	if flags&flagBOS != 0 {
		f, ok := oggFormat(body)
		if !ok {
			return Frame{}, false // e.g. a skeleton stream or a picture
		}
		p.active, p.serial, p.format, p.head = true, serial, f, nil
		p.pages, p.packet, p.packets, p.title, p.granule = nil, nil, 0, "", -1
	}
	if !p.active || serial != p.serial {
		p.discarded += int64(len(page))
		return Frame{}, false
	}
	if p.head == nil {
		p.header(page, segs, body)
		return Frame{}, false
	}
	return Frame{Data: page, Samples: p.advance(int64(binary.LittleEndian.Uint64(page[6:]))), Format: p.format, Head: p.head}, true
}

// advance returns how much audio a page adds, according to its end position.
func (p *oggParser) advance(granule int64) int {
	if granule < 0 { // no packet ends on this page
		return 0
	}
	last := max(p.granule, 0)
	p.granule = granule
	if n := granule - last; n > 0 && n <= int64(p.format.SampleRate)*maxPageGap {
		return int(n)
	}
	return 0 // the encoder began to count somewhere else
}

// header collects the pages that a decoder needs before any audio.
func (p *oggParser) header(page, segs, body []byte) {
	if len(p.pages)+len(page) > maxHead {
		p.active = false
		return
	}
	p.pages = append(p.pages, page...)
	done := false
	for _, s := range segs {
		p.packet = append(p.packet, body[:s]...)
		body = body[s:]
		if s == 255 {
			continue
		}
		if p.packets == 0 && len(p.packet) < 19 { // oggFormat looked at the whole page
			p.active = false
			return
		}
		done = p.headerPacket(p.packet) || done
		p.packet = p.packet[:0]
		p.packets++
	}
	if done {
		p.head = &Head{Data: p.pages, Title: p.title}
		p.pages, p.packet = nil, nil
	}
}

// headerPacket reports whether pkt is the last header packet.
func (p *oggParser) headerPacket(pkt []byte) (last bool) {
	switch p.format.Codec {
	case Opus:
		if p.packets == 1 {
			p.title = commentTitle(bytes.TrimPrefix(pkt, []byte("OpusTags")))
		}
		return p.packets == 1
	case Vorbis:
		if p.packets == 1 && len(pkt) > 7 {
			p.title = commentTitle(pkt[7:])
		}
		return p.packets == 2
	}
	block := pkt
	if p.packets == 0 { // 0x7F "FLAC" version(2) count(2) "fLaC" STREAMINFO
		block = pkt[13:]
	}
	if len(block) >= 4 && block[0]&0x7f == 4 {
		p.title = commentTitle(block[4:])
	}
	return len(block) == 0 || block[0]&0x80 != 0
}

// oggFormat reads the first packet of a stream.
func oggFormat(b []byte) (f Format, ok bool) {
	switch {
	case len(b) >= 30 && bytes.HasPrefix(b, []byte("\x01vorbis")):
		f = Format{Codec: Vorbis, Channels: int(b[11]), SampleRate: int(binary.LittleEndian.Uint32(b[12:]))}
	case len(b) >= 19 && bytes.HasPrefix(b, []byte("OpusHead")):
		f = Format{Codec: Opus, Channels: int(b[9]), SampleRate: 48000} // always, whatever the encoder was fed with
	case len(b) >= 13+4+streamInfoLen && bytes.HasPrefix(b, []byte("\x7fFLAC\x01")) && string(b[9:13]) == "fLaC":
		if f, ok = streamInfo(b[13:]); !ok {
			return f, false
		}
		f.Codec, f.Bits = OggFLAC, 0 // every stream says so itself
	}
	return f, f.valid()
}

// sampleRates that encoders use. Each new one makes the panel convert the backup file.
var sampleRates = []int{8000, 11025, 12000, 16000, 22050, 24000, 32000, 44100, 48000, 64000, 88200, 96000, 176400, 192000}

func (f Format) valid() bool {
	return f.Codec != 0 && f.Channels > 0 && f.Channels <= maxChannels && slices.Contains(sampleRates, f.SampleRate)
}

// commentTitle returns "artist - title" from a Vorbis comment block, which all
// three codecs use. Broken blocks give what could be read.
func commentTitle(b []byte) string {
	next := func() []byte {
		if len(b) < 4 {
			b = nil
			return nil
		}
		n := binary.LittleEndian.Uint32(b)
		b = b[4:]
		if uint64(n) > uint64(len(b)) {
			b = nil
			return nil
		}
		v := b[:n]
		b = b[n:]
		return v
	}
	next() // vendor
	if len(b) < 4 {
		return ""
	}
	n := binary.LittleEndian.Uint32(b)
	b = b[4:]
	var artist, title string
	for ; n > 0 && len(b) > 0; n-- {
		k, v, _ := bytes.Cut(next(), []byte("="))
		if len(k) > 16 || len(v) > 4096 {
			continue
		}
		switch strings.ToUpper(string(k)) {
		case "ARTIST":
			artist = cmpOr(artist, string(v))
		case "TITLE":
			title = cmpOr(title, string(v))
		}
	}
	if artist != "" && title != "" {
		return artist + " - " + title
	}
	return cmpOr(title, artist)
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}
