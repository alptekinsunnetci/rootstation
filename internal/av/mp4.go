package av

import "encoding/binary"

// Fragmented MP4 (ISO/IEC 14496-12 and -15) as HLS uses it: a header with the
// formats, then small fragments with the pictures and the sound of one moment.

const (
	videoTrack = 1
	audioTrack = 2
)

// box writes a box around what f appends.
func box(b []byte, kind string, f func([]byte) []byte) []byte {
	at := len(b)
	b = append(b, 0, 0, 0, 0)
	b = f(append(b, kind...))
	binary.BigEndian.PutUint32(b[at:], uint32(len(b)-at))
	return b
}

func u16(b []byte, v ...int) []byte {
	for _, x := range v {
		b = binary.BigEndian.AppendUint16(b, uint16(x))
	}
	return b
}

func u32(b []byte, v ...uint32) []byte {
	for _, x := range v {
		b = binary.BigEndian.AppendUint32(b, x)
	}
	return b
}

func zeros(b []byte, n int) []byte { return append(b, make([]byte, n)...) }

var matrix = []uint32{0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000}

// Header returns the initialisation segment. Either format may be nil.
func Header(v *Video, a *Audio) []byte {
	b := box(nil, "ftyp", func(b []byte) []byte { return append(b, "iso6\x00\x00\x00\x01iso5iso6mp41"...) })
	return box(b, "moov", func(b []byte) []byte {
		b = box(b, "mvhd", func(b []byte) []byte {
			b = u32(b, 0, 0, 0, 1000, 0, 0x10000)
			b = u32(u32(zeros(u16(b, 0x100), 10), matrix...), 0, 0, 0, 0, 0, 0)
			return u32(b, audioTrack+1)
		})
		if v != nil {
			b = track(b, videoTrack, Clock, "vide", v.displayWidth(), v.Height, func(b []byte) []byte { return box(b, "vmhd", func(b []byte) []byte { return u32(b, 1, 0, 0) }) }, v.entry)
		}
		if a != nil {
			b = track(b, audioTrack, a.Rate, "soun", 0, 0, func(b []byte) []byte { return box(b, "smhd", func(b []byte) []byte { return u32(b, 0, 0) }) }, a.entry)
		}
		return box(b, "mvex", func(b []byte) []byte {
			for id, use := range []bool{videoTrack: v != nil, audioTrack: a != nil} {
				if use {
					b = box(b, "trex", func(b []byte) []byte { return u32(b, 0, uint32(id), 1, 0, 0, 0) })
				}
			}
			return b
		})
	})
}

func (v *Video) displayWidth() int { return v.Width * v.SARWidth / v.SARHeight }

func track(b []byte, id uint32, scale int, kind string, w, h int, media, entry func([]byte) []byte) []byte {
	return box(b, "trak", func(b []byte) []byte {
		b = box(b, "tkhd", func(b []byte) []byte {
			b = u32(b, 3, 0, 0, id, 0, 0, 0, 0)
			volume := 0
			if kind == "soun" {
				volume = 0x100
			}
			b = u32(u16(b, 0, 0, volume, 0), matrix...)
			return u32(b, uint32(w)<<16, uint32(h)<<16)
		})
		return box(b, "mdia", func(b []byte) []byte {
			b = box(b, "mdhd", func(b []byte) []byte { return u16(u32(b, 0, 0, 0, uint32(scale), 0), 0x55C4, 0) }) // language "und"
			b = box(b, "hdlr", func(b []byte) []byte {
				b = append(u32(b, 0, 0), kind...)
				return append(zeros(b, 12), 0)
			})
			return box(b, "minf", func(b []byte) []byte {
				b = media(b)
				b = box(b, "dinf", func(b []byte) []byte {
					return box(b, "dref", func(b []byte) []byte {
						return box(u32(b, 0, 1), "url ", func(b []byte) []byte { return u32(b, 1) })
					})
				})
				return box(b, "stbl", func(b []byte) []byte {
					b = box(b, "stsd", func(b []byte) []byte { return entry(u32(b, 0, 1)) })
					for _, empty := range []string{"stts", "stsc", "stco"} {
						b = box(b, empty, func(b []byte) []byte { return u32(b, 0, 0) })
					}
					return box(b, "stsz", func(b []byte) []byte { return u32(b, 0, 0, 0) })
				})
			})
		})
	})
}

func (v *Video) entry(b []byte) []byte {
	return box(b, "avc1", func(b []byte) []byte {
		b = zeros(u16(zeros(b, 6), 1), 16)
		b = u32(u16(b, v.Width, v.Height), 0x480000, 0x480000, 0)
		b = u16(zeros(u16(b, 1), 32), 24, 0xFFFF)
		b = box(b, "avcC", func(b []byte) []byte { return append(b, v.AVCC()...) })
		if v.SARWidth != v.SARHeight {
			b = box(b, "pasp", func(b []byte) []byte { return u32(b, uint32(v.SARWidth), uint32(v.SARHeight)) })
		}
		if v.HasColour {
			b = box(b, "colr", func(b []byte) []byte {
				b = u16(append(b, "nclx"...), int(v.Primaries), int(v.Transfer), int(v.Matr))
				if v.FullRange {
					return append(b, 0x80)
				}
				return append(b, 0)
			})
		}
		return b
	})
}

func (a *Audio) entry(b []byte) []byte {
	return box(b, "mp4a", func(b []byte) []byte {
		b = u16(zeros(u16(zeros(b, 6), 1), 8), a.Channels, 16, 0, 0)
		rate := uint32(0)
		if a.Rate < 1<<16 {
			rate = uint32(a.Rate) << 16
		}
		b = u32(b, rate)
		return box(b, "esds", func(b []byte) []byte {
			n := len(a.Config)
			b = append(u32(b, 0), 3, byte(23+n), 0, audioTrack, 0, 4, byte(15+n), 0x40, 0x15, 0, 0, 0)
			b = u32(b, 0, 0)
			b = append(append(b, 5, byte(n)), a.Config...)
			return append(b, 6, 1, 2)
		})
	})
}

type sample struct {
	data   []byte
	dur    uint32
	offset int32 // presentation minus decoding time
	key    bool
}

// run holds the samples of one track in a fragment.
type run struct {
	id      uint32
	base    int64 // time of the first sample in the clock of the track
	samples []sample
}

// fragment writes the fragment with the given number.
func fragment(seq uint32, runs ...run) []byte {
	size, count := 0, 0
	for _, r := range runs {
		for _, s := range r.samples {
			size += len(s.data)
			count++
		}
	}
	b := make([]byte, 0, size+count*16+256)
	var fix []int // where the position of the data has to be written
	b = box(b, "moof", func(b []byte) []byte {
		b = box(b, "mfhd", func(b []byte) []byte { return u32(b, 0, seq) })
		for _, r := range runs {
			if len(r.samples) == 0 {
				continue
			}
			b = box(b, "traf", func(b []byte) []byte {
				b = box(b, "tfhd", func(b []byte) []byte { return u32(b, 0x020000, r.id) }) // positions count from the moof box
				b = box(b, "tfdt", func(b []byte) []byte { return binary.BigEndian.AppendUint64(u32(b, 1<<24), uint64(r.base)) })
				return box(b, "trun", func(b []byte) []byte {
					flags := uint32(0x01000701)
					if r.id == videoTrack {
						flags |= 0x800
					}
					b = u32(b, flags, uint32(len(r.samples)), 0)
					fix = append(fix, len(b)-4)
					for _, s := range r.samples {
						f := uint32(0x01010000) // depends on others
						if s.key {
							f = 0x02000000
						}
						b = u32(b, s.dur, uint32(len(s.data)), f)
						if r.id == videoTrack {
							b = u32(b, uint32(s.offset))
						}
					}
					return b
				})
			})
		}
		return b
	})
	at, i := len(b)+8, 0
	for _, r := range runs {
		if len(r.samples) == 0 {
			continue
		}
		binary.BigEndian.PutUint32(b[fix[i]:], uint32(at))
		i++
		for _, s := range r.samples {
			at += len(s.data)
		}
	}
	return box(b, "mdat", func(b []byte) []byte {
		for _, r := range runs {
			for _, s := range r.samples {
				b = append(b, s.data...)
			}
		}
		return b
	})
}
