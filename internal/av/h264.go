package av

import (
	"bytes"
	"encoding/binary"
)

// NAL unit types.
const (
	nalSlice  = 1
	nalIDR    = 5
	nalSEI    = 6
	nalSPS    = 7
	nalPPS    = 8
	nalAUD    = 9
	nalEnd    = 10
	nalStop   = 11
	nalFiller = 12
)

const maxNALs = 2000 // per picture

func isHigh(profile byte) bool {
	switch profile {
	case 100, 110, 122, 244, 44, 83, 86, 118, 128, 138, 139, 134, 135:
		return true
	}
	return false
}

// unescape removes the bytes that keep start codes out of a NAL unit.
func unescape(b []byte) []byte {
	if !bytes.Contains(b, []byte{0, 0, 3}) {
		return b
	}
	out := make([]byte, 0, len(b))
	zeros := 0
	for _, c := range b {
		if zeros >= 2 && c == 3 {
			zeros = 0
			continue
		}
		if c == 0 {
			zeros++
		} else {
			zeros = 0
		}
		out = append(out, c)
	}
	return out
}

// ParseVideo reads the picture format out of a sequence parameter set.
func ParseVideo(sps, pps []byte) (*Video, error) {
	if len(sps) < 4 || len(sps) > 1024 || len(pps) < 2 || len(pps) > 1024 || sps[0]&31 != nalSPS || pps[0]&31 != nalPPS {
		return nil, ErrFormat
	}
	v := &Video{SPS: bytes.Clone(sps), PPS: bytes.Clone(pps), Profile: sps[1], Compat: sps[2], Level: sps[3], chroma: 1}
	r := &bitReader{b: unescape(sps[4:])}
	r.ue() // id
	planes := false
	if isHigh(v.Profile) {
		v.chroma = byte(r.ue())
		if v.chroma > 3 {
			return nil, ErrFormat
		}
		if v.chroma == 3 {
			planes = r.flag()
		}
		v.luma8, v.chroma8 = byte(r.ue()), byte(r.ue())
		if v.luma8 > 6 || v.chroma8 > 6 {
			return nil, ErrFormat
		}
		r.bit()
		if r.flag() { // scaling matrices
			n := 8
			if v.chroma == 3 {
				n = 12
			}
			for i := range n {
				if !r.flag() {
					continue
				}
				size := 16
				if i >= 6 {
					size = 64
				}
				last, next := int32(8), int32(8)
				for range size {
					if next != 0 {
						next = (last + r.se() + 256) % 256
					}
					if next != 0 {
						last = next
					}
				}
			}
		}
	}
	r.ue() // log2_max_frame_num
	switch r.ue() {
	case 0:
		r.ue()
	case 1:
		r.bit()
		r.se()
		r.se()
		n := r.ue()
		if n > 255 {
			return nil, ErrFormat
		}
		for range n {
			r.se()
		}
	}
	r.ue() // reference frames
	r.bit()
	w, h := int64(r.ue())+1, int64(r.ue())+1
	frames := int64(2)
	if r.flag() { // only whole pictures
		frames = 1
	} else {
		r.bit()
	}
	r.bit()
	if w > 1024 || h > 1024 {
		return nil, ErrFormat
	}
	w, h = w*16, h*16*frames
	if r.flag() { // cropping
		x, y := int64(1), frames
		if !planes && (v.chroma == 1 || v.chroma == 2) {
			x = 2
		}
		if !planes && v.chroma == 1 {
			y *= 2
		}
		w -= x * (int64(r.ue()) + int64(r.ue()))
		h -= y * (int64(r.ue()) + int64(r.ue()))
	}
	if r.bad || w < 16 || h < 16 || w > 8192 || h > 8192 {
		return nil, ErrFormat
	}
	v.Width, v.Height = int(w), int(h)
	v.SARWidth, v.SARHeight = 1, 1
	if r.flag() {
		v.usability(r)
	}
	return v, nil
}

var aspects = [17][2]int{{1, 1}, {1, 1}, {12, 11}, {10, 11}, {16, 11}, {40, 33}, {24, 11}, {20, 11}, {32, 11}, {80, 33}, {18, 11}, {15, 11}, {64, 33}, {160, 99}, {4, 3}, {3, 2}, {2, 1}}

// usability reads what is needed out of the optional part.
func (v *Video) usability(r *bitReader) {
	if r.flag() {
		if i := r.bits(8); i == 255 {
			w, h := int(r.bits(16)), int(r.bits(16))
			if w > 0 && h > 0 && !r.bad {
				v.SARWidth, v.SARHeight = w, h
			}
		} else if int(i) < len(aspects) {
			v.SARWidth, v.SARHeight = aspects[i][0], aspects[i][1]
		}
	}
	if r.flag() {
		r.bit()
	}
	if r.flag() {
		r.bits(3)
		full := r.flag()
		if r.flag() {
			p, t, m := byte(r.bits(8)), byte(r.bits(8)), byte(r.bits(8))
			if !r.bad {
				v.HasColour, v.FullRange, v.Primaries, v.Transfer, v.Matr = true, full, p, t, m
			}
		}
	}
	if r.flag() {
		r.ue()
		r.ue()
	}
	if r.flag() {
		units, scale := r.bits(32), r.bits(32)
		if units > 0 && !r.bad {
			if f := float64(scale) / float64(units) / 2; f >= 1 && f <= 300 {
				v.FPS = f
			}
		}
	}
}

// ParseAVCC reads the header of H.264 in FLV and MP4. size is how many bytes
// the length in front of every NAL unit has.
func ParseAVCC(b []byte) (v *Video, size int, err error) {
	if len(b) < 7 || b[0] != 1 {
		return nil, 0, ErrFormat
	}
	size = int(b[4]&3) + 1
	set := func(b []byte, n int) (first, rest []byte, err error) {
		for i := range n {
			if len(b) < 2 || len(b) < 2+int(binary.BigEndian.Uint16(b)) {
				return nil, nil, ErrFormat
			}
			k := 2 + int(binary.BigEndian.Uint16(b))
			if i == 0 {
				first = b[2:k]
			}
			b = b[k:]
		}
		return first, b, nil
	}
	sps, rest, err := set(b[6:], int(b[5]&31))
	if err != nil || len(rest) < 1 {
		return nil, 0, ErrFormat
	}
	pps, _, err := set(rest[1:], int(rest[0]))
	if err != nil {
		return nil, 0, err
	}
	v, err = ParseVideo(sps, pps)
	return v, size, err
}

// AVCC writes the header for MP4 and FLV.
func (v *Video) AVCC() []byte {
	b := []byte{1, v.Profile, v.Compat, v.Level, 0xFF, 0xE1}
	b = append(binary.BigEndian.AppendUint16(b, uint16(len(v.SPS))), v.SPS...)
	b = append(b, 1)
	b = append(binary.BigEndian.AppendUint16(b, uint16(len(v.PPS))), v.PPS...)
	if isHigh(v.Profile) && v.Profile != 244 && v.Profile != 44 {
		b = append(b, 0xFC|v.chroma, 0xF8|v.luma8, 0xF8|v.chroma8, 0)
	}
	return b
}

// Picture collects the NAL units of one picture.
type Picture struct {
	Data     []byte // with lengths of 4 bytes
	Key      bool
	SPS, PPS []byte // when the picture brought its own
	n        int
}

// Add takes one NAL unit and leaves out what players do not need.
func (p *Picture) Add(nal []byte) error {
	if len(nal) == 0 {
		return nil
	}
	if p.n++; p.n > maxNALs {
		return ErrFormat
	}
	switch nal[0] & 31 {
	case nalSPS:
		p.SPS = nal
		return nil
	case nalPPS:
		if p.PPS == nil {
			p.PPS = nal
		}
		return nil
	case nalAUD, nalEnd, nalStop, nalFiller:
		return nil
	case nalIDR:
		p.Key = true
	}
	p.Data = append(binary.BigEndian.AppendUint32(p.Data, uint32(len(nal))), nal...)
	return nil
}

// AddSized takes NAL units that stand behind their length.
func (p *Picture) AddSized(b []byte, size int) error {
	p.Data = make([]byte, 0, len(b)+16)
	for len(b) > 0 {
		if len(b) < size {
			return ErrFormat
		}
		n := 0
		for _, c := range b[:size] {
			n = n<<8 | int(c)
		}
		if b = b[size:]; n > len(b) {
			return ErrFormat
		}
		if err := p.Add(b[:n]); err != nil {
			return err
		}
		b = b[n:]
	}
	return nil
}

// AddStartCodes takes NAL units with start codes, as transport streams have them.
func (p *Picture) AddStartCodes(b []byte) error {
	p.Data = make([]byte, 0, len(b)+16)
	i := bytes.Index(b, []byte{0, 0, 1})
	for i >= 0 {
		b = b[i+3:]
		nal := b
		if i = bytes.Index(b, []byte{0, 0, 1}); i >= 0 {
			nal = b[:i]
		}
		if err := p.Add(bytes.TrimRight(nal, "\x00")); err != nil {
			return err
		}
	}
	return nil
}
