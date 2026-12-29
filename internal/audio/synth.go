package audio

import "encoding/binary"

// Synthetic frames carry a source tag and a counter in their payload, so tests
// and the load generator can prove that no frame was lost, cut or reordered.
// They are structurally valid but are not meant to be listened to.

const synthMark = 0x5A

// SynthFrame builds frame n of a synthetic 44.1 kHz stereo stream.
// For MP3 kbps must be a valid MPEG-1 Layer III bitrate.
func SynthFrame(c Codec, kbps int, tag uint16, n uint32) []byte {
	var b []byte
	off := 0
	if c == AAC {
		size := max(kbps*1000/8*1024/44100, 32)
		b = make([]byte, size)
		b[0], b[1] = 0xFF, 0xF1
		b[2] = 1<<6 | 4<<2
		b[3] = 2<<6 | byte(size>>11)
		b[4] = byte(size >> 3)
		b[5] = byte(size<<5) | 0x1F
		b[6] = 0xFC
		off = 7
	} else {
		idx := 0
		for i, v := range mp3Bitrates1 {
			if v == kbps {
				idx = i
			}
		}
		b = make([]byte, 144000*kbps/44100)
		b[0], b[1], b[2], b[3] = 0xFF, 0xFB, byte(idx<<4), 0
		off = 36
	}
	p := b[off:]
	p[0] = synthMark
	var raw [6]byte
	binary.BigEndian.PutUint16(raw[:], tag)
	binary.BigEndian.PutUint32(raw[2:], n)
	for i, v := range raw { // nibbles, so the payload never contains a sync word
		p[1+2*i], p[2+2*i] = v>>4, v&15
	}
	return b
}

// SynthInfo reads back what SynthFrame stored.
func SynthInfo(c Codec, b []byte) (tag uint16, n uint32, ok bool) {
	off := 36
	if c == AAC {
		off = 7
	}
	if len(b) < off+13 || b[off] != synthMark {
		return 0, 0, false
	}
	var raw [6]byte
	for i := range raw {
		raw[i] = b[off+1+2*i]<<4 | b[off+2+2*i]
	}
	return binary.BigEndian.Uint16(raw[:]), binary.BigEndian.Uint32(raw[2:]), true
}

// OggPage builds one page that contains packet, or its beginning if it is
// longer than a page. It is meant for tests.
func OggPage(serial, seq uint32, granule int64, bos bool, packet []byte) []byte {
	packet = packet[:min(len(packet), 255*255)]
	b := append([]byte("OggS\x00\x00"), make([]byte, 20)...)
	if bos {
		b[5] = flagBOS
	}
	binary.LittleEndian.PutUint64(b[6:], uint64(granule))
	binary.LittleEndian.PutUint32(b[14:], serial)
	binary.LittleEndian.PutUint32(b[18:], seq)
	n := len(packet)
	b = append(b, byte(min(n/255+1, 255)))
	for ; n >= 255; n -= 255 {
		b = append(b, 255)
	}
	if len(packet) < 255*255 { // or else it goes on in the next page
		b = append(b, byte(n))
	}
	b = append(b, packet...)
	binary.LittleEndian.PutUint32(b[22:], pageCRC(b))
	return b
}

// SynthOpusHead builds the headers of a stereo Opus stream with a song title.
func SynthOpusHead(serial uint32, title string) []byte {
	id := append([]byte("OpusHead\x01\x02\x00\x00\x80\xbb\x00\x00"), 0, 0, 0)
	str := func(b []byte, s string) []byte {
		return append(binary.LittleEndian.AppendUint32(b, uint32(len(s))), s...)
	}
	tags := str([]byte("OpusTags"), "test")
	tags = binary.LittleEndian.AppendUint32(tags, 1)
	tags = str(tags, "TITLE="+title)
	return append(OggPage(serial, 0, 0, true, id), OggPage(serial, 1, 0, false, tags)...)
}

// SynthOpusPage is page n of audio, 100 ms long, with a payload that names it.
func SynthOpusPage(serial uint32, tag uint16, n uint32) []byte {
	return OggPage(serial, n+2, int64(n+1)*4800, false, SynthFrame(AAC, 96, tag, n)[7:])
}
