package av

import "bytes"

var aacRates = [13]int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}

// ParseAudio reads an AudioSpecificConfig.
func ParseAudio(b []byte) (*Audio, error) {
	if len(b) < 2 || len(b) > 64 {
		return nil, ErrFormat
	}
	r := &bitReader{b: b}
	object := func() int {
		if o := int(r.bits(5)); o != 31 {
			return o
		}
		return 32 + int(r.bits(6))
	}
	rate := func() int {
		if i := r.bits(4); i == 15 {
			return int(r.bits(24))
		} else if int(i) < len(aacRates) {
			return aacRates[i]
		}
		return 0
	}
	a := &Audio{Config: bytes.Clone(b), Samples: 1024}
	a.Object = object()
	a.Rate = rate()
	a.Channels = int(r.bits(4))
	core := a.Object
	if core == 5 || core == 29 { // the core has half the rate of the whole
		rate()
		core = object()
	}
	if core != 2 {
		return nil, ErrCodec
	}
	if r.flag() {
		a.Samples = 960
	}
	if a.Channels == 7 {
		a.Channels = 8
	} else if a.Channels == 0 || a.Channels > 7 {
		return nil, ErrCodec
	}
	if r.bad || a.Rate < 7350 || a.Rate > 96000 {
		return nil, ErrFormat
	}
	return a, nil
}

// SplitADTS cuts AAC frames with ADTS headers, as transport streams have
// them, and returns their format, the bare frames and the unfinished rest.
func SplitADTS(b []byte) (a *Audio, frames [][]byte, rest []byte, err error) {
	for len(b) >= 7 {
		if b[0] != 0xFF || b[1]&0xF6 != 0xF0 {
			i := bytes.IndexByte(b[1:], 0xFF) // look for the next header
			if i < 0 {
				return a, frames, nil, nil
			}
			b = b[1+i:]
			continue
		}
		n := int(b[3]&3)<<11 | int(b[4])<<3 | int(b[5])>>5
		head := 7
		if b[1]&1 == 0 {
			head = 9
		}
		if n < head {
			return a, frames, nil, ErrFormat
		}
		if n > len(b) {
			break
		}
		if a == nil {
			object, rate, ch := b[2]>>6+1, b[2]>>2&15, b[2]&1<<2|b[3]>>6
			if a, err = ParseAudio([]byte{object<<3 | rate>>1, rate<<7 | ch<<3}); err != nil {
				return nil, nil, nil, err
			}
		}
		frames = append(frames, b[head:n])
		b = b[n:]
	}
	return a, frames, b, nil
}
