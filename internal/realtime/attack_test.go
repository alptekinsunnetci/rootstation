package realtime

import (
	"net"
	"net/netip"
	"regexp"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/stun/v4"
	"github.com/pion/webrtc/v4"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/videolink"
)

// sender is a track of a viewer who sends although nobody asked.
type sender struct{ out atomic.Value }

func (*sender) ID() string                              { return "v" }
func (*sender) RID() string                             { return "" }
func (*sender) StreamID() string                        { return "s" }
func (*sender) Kind() webrtc.RTPCodecType               { return webrtc.RTPCodecTypeVideo }
func (t *sender) Unbind(webrtc.TrackLocalContext) error { return nil }
func (t *sender) Bind(c webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	t.out.Store(c.WriteStream())
	return c.CodecParameters()[0], nil
}

type guest struct {
	s             *Server
	st            *Stream
	v             *Viewer
	pc            *webrtc.PeerConnection
	offer, answer string
	local         netip.AddrPort
	send          func(videolink.Datagram)
	got           atomic.Int64 // pictures
}

// join connects a viewer over the loopback, as the engine does it.
func join(t *testing.T, track *sender) *guest {
	g := &guest{st: live()}
	var err error
	if g.s, err = NewServer(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(g.s.Close)
	u, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { u.Close() })
	u.SetReadBuffer(4 << 20)
	g.local = u.LocalAddr().(*net.UDPAddr).AddrPort()
	g.send = func(d videolink.Datagram) { u.WriteToUDPAddrPort(d.Data, d.Peer) }
	go func() {
		b := make([]byte, 2000)
		for {
			n, from, err := u.ReadFromUDPAddrPort(b)
			if err != nil {
				return
			}
			g.s.Packet(videolink.Datagram{Peer: from, Client: from, Server: g.local, Data: b[:n]}, g.send)
		}
	}()
	var me webrtc.MediaEngine
	if err := me.RegisterDefaultCodecs(); err != nil {
		t.Fatal(err)
	}
	var se webrtc.SettingEngine
	se.SetIncludeLoopbackCandidate(true)
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	if g.pc, err = webrtc.NewAPI(webrtc.WithMediaEngine(&me), webrtc.WithSettingEngine(se)).NewPeerConnection(webrtc.Configuration{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { g.pc.Close() })
	if track != nil {
		_, err = g.pc.AddTrack(track)
	} else {
		_, err = g.pc.AddTransceiverFromKind(webrtc.RTPCodecTypeVideo, webrtc.RTPTransceiverInit{Direction: webrtc.RTPTransceiverDirectionRecvonly})
	}
	if err != nil {
		t.Fatal(err)
	}
	g.pc.OnTrack(func(x *webrtc.TrackRemote, _ *webrtc.RTPReceiver) {
		for {
			if _, _, err := x.ReadRTP(); err != nil {
				return
			}
			g.got.Add(1)
		}
	})
	o, err := g.pc.CreateOffer(nil)
	if err != nil {
		t.Fatal(err)
	}
	gathered := webrtc.GatheringCompletePromise(g.pc)
	g.pc.SetLocalDescription(o)
	<-gathered
	g.offer = g.pc.LocalDescription().SDP
	if g.v, g.answer, err = g.s.Watch(g.st, g.offer, []netip.AddrPort{g.local}); err != nil {
		t.Fatal(err)
	}
	if err := g.pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeAnswer, SDP: g.answer}); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); !g.v.Connected(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("no connection")
		}
	}
	return g
}

func (g *guest) picture(i int) {
	g.st.Picture(&av.Packet{Video: true, Key: i%30 == 0, DTS: int64(i) * 3000, PTS: int64(i) * 3000, Data: units(nal(5, 30000))}, high, false)
}

func megabytes() int64 {
	var m runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m)
	return int64(m.HeapAlloc >> 20)
}

// A request that pretends to come from somebody else must not send him the stream.
func TestForgedAddress(t *testing.T) {
	g := join(t, nil)
	victim, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer victim.Close()
	victim.SetReadBuffer(8 << 20)
	addr := victim.LocalAddr().(*net.UDPAddr).AddrPort()
	var got atomic.Int64
	go func() {
		b := make([]byte, 2000)
		for {
			n, err := victim.Read(b)
			if err != nil {
				return
			}
			got.Add(int64(n))
		}
	}()
	attr := func(text, k string) string {
		return regexp.MustCompile("a=" + k + ":(\\S+)").FindStringSubmatch(text)[1]
	}
	forged := 0
	for i := range 150 {
		if i%30 == 0 {
			m, err := stun.Build(stun.BindingRequest, stun.TransactionID, stun.NewUsername(attr(g.answer, "ice-ufrag")+":"+attr(g.offer, "ice-ufrag")),
				ice.UseCandidate(), ice.AttrControlling(1), ice.PriorityAttr(1<<31-1), stun.NewShortTermIntegrity(attr(g.answer, "ice-pwd")), stun.Fingerprint)
			if err != nil {
				t.Fatal(err)
			}
			g.s.Packet(videolink.Datagram{Peer: addr, Client: addr, Server: g.local, Data: m.Raw}, g.send)
			forged += len(m.Raw)
		}
		g.picture(i)
		time.Sleep(33 * time.Millisecond)
	}
	if got.Load() > 5000 {
		t.Errorf("%d forged bytes brought %d to somebody else", forged, got.Load())
	}
	if !g.v.Connected() || g.got.Load() < 2000 {
		t.Error("the viewer does not get his stream:", g.got.Load(), "packets")
	}
}

// Nobody needs a channel for data.
func TestDataChannels(t *testing.T) {
	s, err := NewServer()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	offer := offerOf(chrome) + "m=application 9 UDP/DTLS/SCTP webrtc-datachannel\r\nc=IN IP4 0.0.0.0\r\na=mid:2\r\na=sctp-port:5000\r\n"
	if err := (&sdp.SessionDescription{}).UnmarshalString(offer); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Watch(live(), offer, nil); err != ErrOffer {
		t.Error(err)
	}
	if n := len(s.port.users); n != 0 {
		t.Error(n, "names are left")
	}
}

// Every new number of a stream costs memory. A viewer only needs a few.
func TestManySources(t *testing.T) {
	track := &sender{}
	g := join(t, track)
	for track.out.Load() == nil {
		time.Sleep(10 * time.Millisecond)
	}
	before := megabytes()
	out := track.out.Load().(webrtc.TrackLocalWriter)
	for i := range 20_000 {
		out.WriteRTP(&rtp.Header{Version: 2, PayloadType: 102, SSRC: uint32(1000 + i), SequenceNumber: 1}, []byte{1})
		if i%100 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	time.Sleep(300 * time.Millisecond)
	if n := megabytes() - before; n > 10 || !g.v.Connected() {
		t.Error("streams of a viewer cost", n, "MB; connected:", g.v.Connected())
	}
	for i := range 200 {
		g.pc.WriteRTCP([]rtcp.Packet{&rtcp.PictureLossIndication{MediaSSRC: uint32(5000 + i)}})
	}
	select {
	case <-g.v.Done():
	case <-time.After(3 * time.Second):
		t.Error("reports about 200 streams that do not exist are accepted")
	}
	if strings.Contains(g.answer, "ice-lite") {
		t.Error("ICE lite does not check addresses")
	}
	for end := time.Now().Add(3 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		g.s.port.mu.Lock()
		n := len(g.s.port.users) + len(g.s.port.ways)
		g.s.port.mu.Unlock()
		if n == 0 {
			break
		}
		if time.Now().After(end) {
			t.Fatal(n, "names and addresses are left")
		}
	}
}
