package av

import (
	"encoding/binary"
	"io"
)

// FLV tags are what RTMP carries. A Tags value turns them into packets.
type Tags struct {
	Video *Video // nil until its header has come
	Audio *Audio
	size  int // of NAL unit lengths

	started bool
	last    uint32
	ms      int64
}

// Time turns the 32 bit clock of RTMP, which starts again after 49 days, into
// ticks. Small steps back are possible, because audio and video take turns.
func (t *Tags) Time(ms uint32) int64 {
	if !t.started {
		t.started, t.last, t.ms = true, ms, int64(ms)
	}
	t.ms += int64(int32(ms - t.last))
	t.last = ms
	return t.ms * Clock / 1000
}

// Tag reads the body of an audio or video tag. A nil packet without an error
// means that there is nothing to play in it. The formats in t are replaced,
// never changed, so the caller sees a new header by comparing pointers.
func (t *Tags) Tag(video bool, ms uint32, b []byte) (*Packet, error) {
	at := t.Time(ms)
	if !video {
		return t.sound(at, b)
	}
	if len(b) < 1 {
		return nil, ErrFormat
	}
	if b[0]&0x80 != 0 { // extended header for newer codecs
		if len(b) >= 5 && string(b[1:5]) == "avc1" {
			return t.extended(at, b)
		}
		return nil, ErrCodec
	}
	if b[0]&15 != 7 {
		return nil, ErrCodec
	}
	if b[0]>>4 == 5 { // a command of the player protocol
		return nil, nil
	}
	if len(b) < 5 {
		return nil, ErrFormat
	}
	offset := int64(int32(uint32(b[2])<<24|uint32(b[3])<<16|uint32(b[4])<<8) >> 8)
	switch b[1] {
	case 0:
		return nil, t.header(b[5:])
	case 1:
		return t.picture(at, offset, b[5:])
	}
	return nil, nil
}

func (t *Tags) extended(at int64, b []byte) (*Packet, error) {
	switch b[0] & 15 {
	case 0:
		return nil, t.header(b[5:])
	case 1:
		if len(b) < 8 {
			return nil, ErrFormat
		}
		return t.picture(at, int64(int32(uint32(b[5])<<24|uint32(b[6])<<16|uint32(b[7])<<8)>>8), b[8:])
	case 3:
		return t.picture(at, 0, b[5:])
	}
	return nil, nil
}

func (t *Tags) header(b []byte) error {
	v, size, err := ParseAVCC(b)
	if err != nil {
		return err
	}
	t.size = size
	if !v.Same(t.Video) {
		t.Video = v
	}
	return nil
}

func (t *Tags) picture(at, offset int64, b []byte) (*Packet, error) {
	if t.size == 0 {
		return nil, nil // no header yet
	}
	var p Picture
	if err := p.AddSized(b, t.size); err != nil {
		return nil, err
	}
	if p.SPS != nil && p.PPS != nil {
		if v, err := ParseVideo(p.SPS, p.PPS); err == nil && !v.Same(t.Video) {
			t.Video = v
		}
	}
	if len(p.Data) == 0 {
		return nil, nil
	}
	return &Packet{Video: true, Key: p.Key, DTS: at, PTS: at + offset*Clock/1000, Data: p.Data}, nil
}

func (t *Tags) sound(at int64, b []byte) (*Packet, error) {
	if len(b) < 2 {
		return nil, nil
	}
	if b[0]>>4 != 10 {
		return nil, ErrCodec
	}
	if b[1] == 0 {
		a, err := ParseAudio(b[2:])
		if err != nil {
			return nil, err
		}
		if !a.Same(t.Audio) {
			t.Audio = a
		}
		return nil, nil
	}
	if t.Audio == nil || len(b) == 2 {
		return nil, nil
	}
	return &Packet{Key: true, DTS: at, PTS: at, Data: b[2:]}, nil
}

// VideoHeader and the following functions write bodies of FLV tags.
func VideoHeader(v *Video) []byte { return append([]byte{0x17, 0, 0, 0, 0}, v.AVCC()...) }

func AudioHeader(a *Audio) []byte { return append([]byte{0xAF, 0}, a.Config...) }

func Body(p *Packet) []byte {
	if !p.Video {
		return append([]byte{0xAF, 1}, p.Data...)
	}
	kind := byte(0x27)
	if p.Key {
		kind = 0x17
	}
	o := (p.PTS - p.DTS) * 1000 / Clock
	return append([]byte{kind, 1, byte(o >> 16), byte(o >> 8), byte(o)}, p.Data...)
}

// FLVHead is the beginning of an FLV file.
func FLVHead(video, audio bool) []byte {
	f := byte(0)
	if audio {
		f |= 4
	}
	if video {
		f |= 1
	}
	return []byte{'F', 'L', 'V', 1, f, 0, 0, 0, 9, 0, 0, 0, 0}
}

// AppendTag adds a whole tag of an FLV file to b.
func AppendTag(b []byte, video bool, ms uint32, body []byte) []byte {
	kind := byte(8)
	if video {
		kind = 9
	}
	n := len(body)
	b = append(b, kind, byte(n>>16), byte(n>>8), byte(n), byte(ms>>16), byte(ms>>8), byte(ms), byte(ms>>24), 0, 0, 0)
	b = append(b, body...)
	return binary.BigEndian.AppendUint32(b, uint32(n+11))
}

// ReadFLVHead reads the beginning of an FLV file.
func ReadFLVHead(r io.Reader) error {
	b := make([]byte, 13)
	if _, err := io.ReadFull(r, b); err != nil {
		return err
	}
	if string(b[:3]) != "FLV" || binary.BigEndian.Uint32(b[5:]) != 9 {
		return ErrFormat
	}
	return nil
}

// ReadTag reads one tag of an FLV file. kind is 8 for audio, 9 for video.
func ReadTag(r io.Reader, limit int) (kind byte, ms uint32, body []byte, err error) {
	var h [11]byte
	if _, err = io.ReadFull(r, h[:]); err != nil {
		return
	}
	n := int(h[1])<<16 | int(h[2])<<8 | int(h[3])
	if n > limit {
		return 0, 0, nil, ErrFormat
	}
	body = make([]byte, n+4)
	if _, err = io.ReadFull(r, body); err != nil {
		return
	}
	return h[0] & 31, uint32(h[7])<<24 | uint32(h[4])<<16 | uint32(h[5])<<8 | uint32(h[6]), body[:n], nil
}
