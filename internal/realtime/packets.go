// Package realtime sends live video to browsers by WebRTC, with a delay of
// less than a second. Connections, encryption and the repetition of lost
// packets come from the Pion library; how the stream is packed and spread is
// here. It knows nothing about stations or viewers' rights.
package realtime

import (
	"encoding/binary"
	"math/rand/v2"
	"time"

	"rootstation.com/broadcast-server/internal/av"
)

const (
	payloadSize = 1160 // fits every line with room for all headers
	opusClock   = 48000
)

// frame is one picture or one piece of sound, cut into RTP payloads.
type frame struct {
	video    bool
	key      bool
	at       uint32 // RTP time
	pts      int64  // the same in ticks of the stream, common to picture and sound
	payloads [][]byte
}

// packPicture cuts a picture into payloads as in RFC 6184, packetization mode 1.
// Encoders for live streams cut their pictures into many small slices. Those
// go together, because every packet costs the same work.
func packPicture(p *av.Packet, v *av.Video) (out [][]byte) {
	var small [][]byte
	size := 1
	flush := func() {
		switch len(small) {
		case 0:
			return
		case 1:
			out = append(out, small[0])
		default: // type STAP-A
			b := make([]byte, 1, size)
			for _, nal := range small {
				b[0] = max(b[0], nal[0]&0x60)
				b = append(binary.BigEndian.AppendUint16(b, uint16(len(nal))), nal...)
			}
			b[0] |= 24
			out = append(out, b)
		}
		small, size = nil, 1
	}
	add := func(nal []byte) {
		if len(nal) == 0 {
			return
		}
		if size+2+len(nal) > payloadSize {
			flush()
		}
		if len(nal) <= payloadSize {
			small, size = append(small, nal), size+2+len(nal)
			return
		}
		head, kind := nal[0]&0xE0|28, nal[0]&0x1F // fragments, type FU-A
		for rest, first := nal[1:], true; len(rest) > 0; first = false {
			n := min(len(rest), payloadSize-2)
			b := make([]byte, 2+n)
			b[0], b[1] = head, kind
			if first {
				b[1] |= 0x80
			}
			if n == len(rest) {
				b[1] |= 0x40
			}
			copy(b[2:], rest[:n])
			out, rest = append(out, b), rest[n:]
		}
	}
	if p.Key { // a viewer may begin here
		add(v.SPS)
		add(v.PPS)
	}
	for b := p.Data; len(b) > 4; {
		n := int(binary.BigEndian.Uint32(b))
		if n <= 0 || n > len(b)-4 {
			break
		}
		if nal := b[4 : 4+n]; nal[0]&0x1F < 7 || nal[0]&0x1F > 9 { // not the headers again
			add(nal)
		}
		b = b[4+n:]
	}
	flush()
	return out
}

// line gives picture and sound of changing encoders one time without jumps.
type line struct {
	shift int64
	last  int64
	wall  time.Time
	base  int64 // of the RTP times, so that nothing can be guessed from them
}

func newLine() line { return line{base: rand.Int64N(1 << 31)} }

// at maps the time of a picture. Sound uses the shift of the pictures.
func (l *line) at(pts int64, now time.Time) int64 {
	t := pts + l.shift
	if d := t - l.last; l.wall.IsZero() || d < -av.Clock || d > 3*av.Clock || d < 0 && now.Sub(l.wall) > time.Second {
		t = l.last + int64(now.Sub(l.wall).Seconds()*av.Clock)
		if l.wall.IsZero() {
			t = l.base
		}
		l.shift = t - pts
	}
	l.last, l.wall = t, now
	return t
}
