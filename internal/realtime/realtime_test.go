package realtime

import (
	"bytes"
	"encoding/binary"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/pion/rtp/codecs"
	"github.com/pion/sdp/v3"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/videolink"
)

var high = &av.Video{Profile: 0x64, Compat: 0, Level: 31, Width: 1280, Height: 720, SPS: []byte{0x67, 0x64, 0, 31, 1, 2, 3}, PPS: []byte{0x68, 1, 2}}

func nal(kind byte, size int) []byte {
	b := bytes.Repeat([]byte{0xA5}, size)
	b[0] = 0x60 | kind
	return b
}

func units(list ...[]byte) (b []byte) {
	for _, x := range list {
		b = append(binary.BigEndian.AppendUint32(b, uint32(len(x))), x...)
	}
	return b
}

func TestPackPicture(t *testing.T) {
	for _, size := range []int{1, 2, payloadSize - 1, payloadSize, payloadSize + 1, 2 * payloadSize, 300_000} {
		p := &av.Packet{Video: true, Key: true, Data: units(nal(6, 20), nal(7, 9), nal(8, 9), nal(5, size))}
		var got []byte
		d := codecs.H264Packet{}
		for _, x := range packPicture(p, high) {
			if len(x) > payloadSize {
				t.Fatal(size, "payload of", len(x))
			}
			b, err := d.Unmarshal(x)
			if err != nil {
				t.Fatal(size, err)
			}
			got = append(got, b...)
		}
		var want []byte
		for _, x := range [][]byte{high.SPS, high.PPS, nal(6, 20), nal(5, size)} {
			want = append(append(want, 0, 0, 0, 1), x...)
		}
		if !bytes.Equal(got, want) {
			t.Error(size, "comes back differently")
		}
	}
	// Many small slices share a few packets.
	var slices [][]byte
	for range 40 {
		slices = append(slices, nal(1, 150))
	}
	if n := len(packPicture(&av.Packet{Video: true, Data: units(slices...)}, high)); n != 6 {
		t.Error(n, "packets for 6 kB in 40 slices")
	}
	// Lengths that lie.
	for _, b := range [][]byte{nil, {0, 0, 0, 1}, {0, 0, 0, 9, 1}, {255, 255, 255, 255, 1, 2}, {0, 0, 0, 0, 1}} {
		if x := packPicture(&av.Packet{Video: true, Data: b}, high); len(x) > 0 {
			t.Error(b, x)
		}
	}
}

func TestLine(t *testing.T) {
	l := newLine()
	now := time.Now()
	first := l.at(5000, now)
	if d := l.at(5000+3000, now.Add(33*time.Millisecond)) - first; d != 3000 {
		t.Error("step", d)
	}
	// Another encoder begins at zero, ten seconds later.
	now = now.Add(10 * time.Second)
	if d := l.at(0, now) - first; d < 10*av.Clock-100 || d > 10*av.Clock+3100 {
		t.Error("jump", d)
	}
	if d := l.at(3000, now) - l.at(0, now); d != 3000 {
		t.Error("after the jump", d)
	}
}

func TestPort(t *testing.T) {
	p := newPort()
	stun := append([]byte{0, 1, 0, 0, 0x21, 0x12, 0xA4, 0x42}, make([]byte, 12)...)
	srt := append([]byte{0x80, 0, 0, 0, 0, 0, 0, 0}, make([]byte, 40)...)
	from := netip.MustParseAddrPort("203.0.113.7:5000")
	sent := 0
	send := func(videolink.Datagram) { sent++ }
	if p.put(videolink.Datagram{Client: from, Data: srt}, send) {
		t.Fatal("SRT was taken")
	}
	if !p.put(videolink.Datagram{Client: from, Data: stun}, send) || !p.put(videolink.Datagram{Client: from, Data: []byte{22, 1}}, send) {
		t.Fatal("WebRTC was not taken")
	}
	// Many invented addresses must not push out a viewer who is active.
	for i := range 3 * maxWays {
		a := netip.AddrPortFrom(netip.AddrFrom4([4]byte{10, byte(i >> 16), byte(i >> 8), byte(i)}), 1)
		p.put(videolink.Datagram{Client: a, Data: stun}, send)
		if i%1000 == 0 {
			if _, ok := p.way(from); !ok {
				t.Fatal("forgotten after", i)
			}
		}
	}
	if len(p.ways)+len(p.old) > 2*maxWays {
		t.Error("too many addresses are kept")
	}
	p.WriteTo([]byte("x"), stand4)
	if sent != 0 {
		t.Error("sent to a stranger")
	}
}

const offerHead = "v=0\r\no=- 1 2 IN IP4 127.0.0.1\r\ns=-\r\nt=0 0\r\na=group:BUNDLE 0 1\r\na=msid-semantic: WMS\r\n"

func offerOf(video string) string {
	common := "c=IN IP4 0.0.0.0\r\na=rtcp:9 IN IP4 0.0.0.0\r\na=ice-ufrag:abcd\r\na=ice-pwd:abcdefghijklmnopqrstuvwx\r\na=ice-options:trickle\r\n" +
		"a=fingerprint:sha-256 " + strings.TrimSuffix(strings.Repeat("AB:", 32), ":") + "\r\na=setup:actpass\r\na=recvonly\r\na=rtcp-mux\r\n"
	return offerHead + "m=video 9 UDP/TLS/RTP/SAVPF 96 102 104 106\r\n" + common + "a=mid:0\r\na=rtpmap:96 VP8/90000\r\n" + video +
		"m=audio 9 UDP/TLS/RTP/SAVPF 111 0\r\n" + common + "a=mid:1\r\na=rtpmap:111 opus/48000/2\r\na=fmtp:111 minptime=10;useinbandfec=1\r\na=rtpmap:0 PCMU/8000\r\n"
}

const (
	chrome = "a=rtpmap:102 H264/90000\r\na=fmtp:102 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42001f\r\n" +
		"a=rtpmap:104 H264/90000\r\na=fmtp:104 level-asymmetry-allowed=1;packetization-mode=0;profile-level-id=64001f\r\n" +
		"a=rtpmap:106 H264/90000\r\na=fmtp:106 level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=64001f\r\n"
	plain = "a=rtpmap:102 H264/90000\r\na=fmtp:102 packetization-mode=1;profile-level-id=42e01f\r\n"
	none  = "a=rtpmap:102 H265/90000\r\n"
)

func TestChoose(t *testing.T) {
	for video, want := range map[string]uint8{offerOf(chrome): 106, offerOf(plain): 102, offerOf(none): 0} {
		var o sdp.SessionDescription
		if err := o.UnmarshalString(video); err != nil {
			t.Fatal(err)
		}
		v, a, err := choose(&o, high)
		if want == 0 {
			if err != ErrOffer {
				t.Error("no H.264, but", v, err)
			}
			continue
		}
		if err != nil || uint8(v.PayloadType) != want || a == nil || a.PayloadType != 111 {
			t.Error(want, v, a, err)
		}
	}
}

// live is a stream that viewers can join.
func live() *Stream {
	st := NewStream("tv1")
	st.Picture(&av.Packet{Video: true, Key: true, Data: units(nal(5, 100))}, high, true)
	return st
}

// Offers come from strangers. Nothing in them may stop the service.
func FuzzOffer(f *testing.F) {
	s, err := NewServer()
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(s.Close)
	for _, x := range []string{chrome, plain, none} {
		f.Add(offerOf(x))
	}
	f.Fuzz(func(t *testing.T, offer string) {
		st := live()
		v, answer, err := s.Watch(st, offer, []netip.AddrPort{netip.MustParseAddrPort("203.0.113.1:9000")})
		if (err == nil) != (v != nil) || err == nil && !strings.Contains(answer, "203.0.113.1 9000 typ host") {
			t.Fatal(err, answer)
		}
		if v != nil {
			v.Close()
		}
		if st.Viewers() != 0 {
			t.Fatal("a viewer is left")
		}
	})
}

// What comes in on the UDP port, too.
func FuzzPacket(f *testing.F) {
	s, err := NewServer()
	if err != nil {
		f.Fatal(err)
	}
	f.Cleanup(s.Close)
	f.Add([]byte{0, 1, 0, 0, 0x21, 0x12, 0xA4, 0x42, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, []byte{22, 254, 253, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 1})
	f.Fuzz(func(t *testing.T, a, b []byte) {
		from := netip.MustParseAddrPort("203.0.113.7:5000")
		for _, x := range [][]byte{a, b} {
			s.Packet(videolink.Datagram{Client: from, Data: x}, func(videolink.Datagram) {})
		}
	})
}
