package av

import "encoding/binary"

// A recording is a header followed by the fragments of a live stream, which
// together are one MP4 file. Its times are moved so that they begin at zero.

// RecordHeader is Header with room for the length of the file.
func RecordHeader(v *Video, a *Audio) []byte {
	b := Header(v, a)
	// Insert the box "mehd" at the beginning of "mvex", which ends the header.
	add := box(nil, "mehd", func(b []byte) []byte { return binary.BigEndian.AppendUint64(u32(b, 1<<24), 0) })
	moov, mvex := find(b, "moov"), 0
	mvex = moov + 8 + find(b[moov+8:], "mvex")
	out := append(append(append([]byte{}, b[:mvex+8]...), add...), b[mvex+8:]...)
	for _, at := range []int{moov, mvex} {
		binary.BigEndian.PutUint32(out[at:], binary.BigEndian.Uint32(out[at:])+uint32(len(add)))
	}
	return out
}

// SetLength writes the length of the recording into its header.
func SetLength(head []byte, dur int64) {
	moov := find(head, "moov")
	if moov < 0 {
		return
	}
	mvex := find(head[moov+8:], "mvex")
	if mvex < 0 {
		return
	}
	in := head[moov+8+mvex+8:]
	if at := find(in, "mehd"); at >= 0 && len(in) >= at+20 {
		binary.BigEndian.PutUint64(in[at+12:], uint64(dur*1000/Clock)) // the header counts milliseconds
	}
}

// find returns the position of the first box of a kind, or -1.
func find(b []byte, kind string) int {
	for at := 0; at+8 <= len(b); {
		n := int(binary.BigEndian.Uint32(b[at:]))
		if string(b[at+4:at+8]) == kind {
			return at
		}
		if n < 8 || n > len(b)-at {
			break
		}
		at += n
	}
	return -1
}

// times calls f for the start time of every track of a fragment. f gets the
// time in the clock of the track and returns the new one.
func times(part []byte, f func(track uint32, t uint64) uint64) {
	at := find(part, "moof")
	if at < 0 {
		return
	}
	in := part[at+8 : at+int(binary.BigEndian.Uint32(part[at:]))]
	for len(in) >= 8 {
		n := int(binary.BigEndian.Uint32(in))
		if n < 8 || n > len(in) {
			return
		}
		if string(in[4:8]) == "traf" {
			traf := in[8:n]
			hd, dt := find(traf, "tfhd"), find(traf, "tfdt")
			if hd >= 0 && dt >= 0 {
				t := traf[dt+12:]
				binary.BigEndian.PutUint64(t, f(binary.BigEndian.Uint32(traf[hd+12:]), binary.BigEndian.Uint64(t)))
			}
		}
		in = in[n:]
	}
}

// Start is the earliest time in a part, in units of Clock.
func (p *Part) Start(a *Audio) int64 {
	first := int64(-1)
	times(p.Data, func(track uint32, t uint64) uint64 {
		x := int64(t)
		if track == audioTrack && a != nil {
			x = x * Clock / int64(a.Rate)
		}
		if first < 0 || x < first {
			first = x
		}
		return t
	})
	return max(first, 0)
}

// Moved is a copy of the part that begins earlier by the given time. It also
// returns the time of its first picture.
func (p *Part) Moved(by int64, a *Audio) (data []byte, at int64) {
	data = append([]byte{}, p.Data...)
	times(data, func(track uint32, t uint64) uint64 {
		d := by
		if track == audioTrack && a != nil {
			d = by * int64(a.Rate) / Clock
		}
		x := max(int64(t)-d, 0)
		if track == videoTrack {
			at = x
		}
		return uint64(x)
	})
	return data, at
}

// Point is a place in a recording where playing can begin.
type Point struct {
	Time   int64 // in units of Clock
	Offset int64
}

// Tail ends a recording with a table of these points, so that programs find
// a moment without reading the whole file.
func Tail(points []Point) []byte {
	b := box(nil, "mfra", func(b []byte) []byte {
		b = box(b, "tfra", func(b []byte) []byte {
			b = u32(b, 1<<24, videoTrack, 0, uint32(len(points)))
			for _, p := range points {
				b = binary.BigEndian.AppendUint64(binary.BigEndian.AppendUint64(b, uint64(p.Time)), uint64(p.Offset))
				b = append(b, 1, 1, 1)
			}
			return b
		})
		return box(b, "mfro", func(b []byte) []byte { return u32(b, 0, 0) })
	})
	binary.BigEndian.PutUint32(b[len(b)-4:], uint32(len(b)))
	return b
}
