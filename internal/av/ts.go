package av

import "slices"

// TS takes an MPEG transport stream apart, as SRT carries it. It reads the
// first program with H.264 and AAC. Pictures with missing pieces are left out.
type TS struct {
	Video *Video // nil until the first key frame
	Audio *Audio

	rest         []byte // of a packet
	pmt          int    // -1: not known
	tables       [2]table
	video, audio *pes
	sound        []byte // the beginning of an AAC frame
	clock        int64  // the last time, for the 33 bits of the stream
	hasClock     bool
	Lost         int // interruptions in the numbering of packets
}

const (
	tsPacket  = 188
	maxPES    = 8 << 20
	pesHeader = 9
)

type table struct {
	b    []byte
	next int8
	want int
}

type pes struct {
	pid     int
	next    int8 // number of the next packet; -1: any
	open    bool
	damaged bool
	want    int // length of the rest; 0: until the next one begins
	b       []byte
}

func NewTS() *TS { return &TS{pmt: -1} }

// Write takes any piece of the stream and calls out for every packet in it.
func (t *TS) Write(b []byte, out func(*Packet) error) error {
	if len(t.rest) > 0 {
		n := min(tsPacket-len(t.rest), len(b))
		t.rest = append(t.rest, b[:n]...)
		b = b[n:]
		if len(t.rest) < tsPacket {
			return nil
		}
		if err := t.packet(t.rest, out); err != nil {
			return err
		}
		t.rest = t.rest[:0]
	}
	for len(b) > 0 {
		if b[0] != 0x47 { // look for the next packet
			i := slices.Index(b, 0x47)
			if i < 0 {
				return nil
			}
			b = b[i:]
		}
		if len(b) < tsPacket {
			t.rest = append(t.rest[:0], b...)
			return nil
		}
		if err := t.packet(b[:tsPacket], out); err != nil {
			return err
		}
		b = b[tsPacket:]
	}
	return nil
}

func (t *TS) packet(b []byte, out func(*Packet) error) error {
	start, pid, cc := b[1]&0x40 != 0, int(b[1]&0x1F)<<8|int(b[2]), int8(b[3]&15)
	if b[1]&0x80 != 0 || b[3]&0xC0 != 0 || b[3]&0x10 == 0 {
		return nil // damaged, scrambled, or without content
	}
	jump := false
	body := b[4:]
	if b[3]&0x20 != 0 {
		n := int(body[0])
		if n >= len(body) {
			return nil
		}
		jump = n > 0 && body[1]&0x80 != 0
		body = body[1+n:]
	}
	switch {
	case pid == 0:
		return t.section(&t.tables[0], start, cc, body)
	case pid == t.pmt:
		return t.section(&t.tables[1], start, cc, body)
	case t.video != nil && pid == t.video.pid:
		return t.piece(t.video, start, cc, jump, body, out)
	case t.audio != nil && pid == t.audio.pid:
		return t.piece(t.audio, start, cc, jump, body, out)
	}
	return nil
}

// section collects a table of the program.
func (t *TS) section(x *table, start bool, cc int8, b []byte) error {
	if start {
		if len(b) < 1 || len(b) < 1+int(b[0])+3 {
			return nil
		}
		b = b[1+int(b[0]):]
		x.b, x.want = x.b[:0], 3+(int(b[1]&15)<<8|int(b[2]))
	} else if x.want == 0 || cc != x.next {
		x.want = 0
		return nil
	}
	x.next = (cc + 1) & 15
	x.b = append(x.b, b...)
	if len(x.b) < x.want {
		return nil
	}
	s := x.b[:x.want]
	x.want = 0
	if len(s) < 12 || s[5]&1 == 0 || crc32(s) != 0 {
		return nil
	}
	body := s[8 : len(s)-4]
	if s[0] == 0 {
		for ; len(body) >= 4; body = body[4:] {
			if body[0]|body[1] != 0 { // 0 is the network
				t.pmt = int(body[2]&0x1F)<<8 | int(body[3])
				break
			}
		}
		return nil
	}
	if s[0] == 2 {
		return t.program(body)
	}
	return nil
}

func (t *TS) program(b []byte) error {
	if len(b) < 4 {
		return nil
	}
	n := int(b[2]&15)<<8 | int(b[3])
	if len(b) < 4+n {
		return nil
	}
	video, audio, other := -1, -1, false
	for b = b[4+n:]; len(b) >= 5; {
		kind, pid, n := b[0], int(b[1]&0x1F)<<8|int(b[2]), int(b[3]&15)<<8|int(b[4])
		switch {
		case kind == 0x1B && video < 0:
			video = pid
		case kind == 0x0F && audio < 0:
			audio = pid
		case slices.Contains([]byte{0x01, 0x02, 0x03, 0x04, 0x10, 0x11, 0x24, 0x33, 0x81, 0x87}, kind):
			other = true // MPEG-2, MPEG-4, HEVC, VVC, MP2, LATM, AC-3
		}
		if len(b) < 5+n {
			break
		}
		b = b[5+n:]
	}
	if other && (video < 0 || audio < 0) {
		return ErrCodec
	}
	set := func(p **pes, pid int) {
		if pid < 0 {
			*p = nil
		} else if *p == nil || (*p).pid != pid {
			*p = &pes{pid: pid, next: -1}
		}
	}
	set(&t.video, video)
	set(&t.audio, audio)
	return nil
}

// piece adds the content of one packet to a picture or a block of sound.
func (t *TS) piece(p *pes, start bool, cc int8, jump bool, b []byte, out func(*Packet) error) error {
	if p.next >= 0 && cc != p.next && !jump {
		if cc == (p.next+15)&15 {
			return nil // sent twice
		}
		p.damaged = true
		t.Lost++
	}
	p.next = (cc + 1) & 15
	if start {
		if err := t.finish(p, out); err != nil {
			return err
		}
		p.open, p.damaged, p.b, p.want = true, false, make([]byte, 0, max(cap(p.b)/2, 4096)), 0
	}
	if !p.open {
		return nil
	}
	if len(p.b)+len(b) > maxPES {
		return ErrFormat
	}
	p.b = append(p.b, b...)
	if start && len(p.b) >= 6 {
		if n := int(p.b[4])<<8 | int(p.b[5]); n > 0 {
			p.want = 6 + n
		}
	}
	if p.want > 0 && len(p.b) >= p.want { // no need to wait for the next one
		p.b = p.b[:p.want]
		return t.finish(p, out)
	}
	return nil
}

func (t *TS) finish(p *pes, out func(*Packet) error) error {
	if !p.open {
		return nil
	}
	p.open = false
	b := p.b
	if p == t.audio && p.damaged {
		t.sound = nil
	}
	if p.damaged || p.want > len(b) || len(b) < pesHeader || b[0] != 0 || b[1] != 0 || b[2] != 1 || len(b) < pesHeader+int(b[8]) {
		return nil
	}
	head, body := b[pesHeader:pesHeader+int(b[8])], b[pesHeader+int(b[8]):]
	if b[7]&0x80 == 0 || len(head) < 5 {
		return nil // without a time
	}
	pts := t.time(head)
	dts := pts
	if b[7]&0x40 != 0 && len(head) >= 10 {
		dts = t.time(head[5:])
	}
	if p == t.video {
		return t.picture(dts, pts, body, out)
	}
	return t.frames(pts, body, out)
}

// time reads 33 bits and counts on when they start again after 26 hours.
func (t *TS) time(b []byte) int64 {
	v := int64(b[0]>>1&7)<<30 | int64(b[1])<<22 | int64(b[2]>>1)<<15 | int64(b[3])<<7 | int64(b[4]>>1)
	if !t.hasClock {
		t.hasClock, t.clock = true, v
	}
	d := (v - t.clock) & (1<<33 - 1)
	if d >= 1<<32 {
		d -= 1 << 33
	}
	t.clock += d
	return t.clock
}

func (t *TS) picture(dts, pts int64, b []byte, out func(*Packet) error) error {
	var p Picture
	if err := p.AddStartCodes(b); err != nil {
		return err
	}
	if p.SPS != nil && p.PPS != nil {
		v, err := ParseVideo(slices.Clone(p.SPS), slices.Clone(p.PPS))
		if err != nil {
			return err
		}
		if !v.Same(t.Video) {
			t.Video = v
		}
	}
	if len(p.Data) == 0 || t.Video == nil {
		return nil
	}
	return out(&Packet{Video: true, Key: p.Key, DTS: dts, PTS: pts, Data: p.Data})
}

func (t *TS) frames(at int64, b []byte, out func(*Packet) error) error {
	carried := len(t.sound) > 0
	a, frames, rest, err := SplitADTS(append(t.sound, b...))
	if err != nil {
		t.sound = nil
		return err
	}
	t.sound = slices.Clone(rest)
	if len(t.sound) > 1<<14 {
		return ErrFormat
	}
	if a != nil && !a.Same(t.Audio) {
		t.Audio = a
	}
	for i, f := range frames {
		n := int64(t.Audio.Samples) * Clock / int64(t.Audio.Rate)
		if i == 0 && carried { // it began in the block before
			at -= n
		}
		if err := out(&Packet{Key: true, DTS: at, PTS: at, Data: f}); err != nil {
			return err
		}
		at += n
	}
	return nil
}

var crcTable = func() (t [256]uint32) {
	for i := range t {
		c := uint32(i) << 24
		for range 8 {
			c = c<<1 ^ c>>31*0x04C11DB7
		}
		t[i] = c
	}
	return
}()

// crc32 is the checksum of the tables; over a table with its checksum it is 0.
func crc32(b []byte) uint32 {
	c := uint32(0xFFFFFFFF)
	for _, x := range b {
		c = c<<8 ^ crcTable[byte(c>>24)^x]
	}
	return c
}
