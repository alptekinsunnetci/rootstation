package realtime

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pion/ice/v4"
	"github.com/pion/interceptor"
	"github.com/pion/interceptor/pkg/nack"
	"github.com/pion/logging"
	"github.com/pion/rtcp"
	"github.com/pion/rtp"
	"github.com/pion/sdp/v3"
	"github.com/pion/transport/v5/packetio"
	"github.com/pion/webrtc/v4"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/videolink"
)

const (
	maxOffer   = 64 << 10
	queue      = 90                   // frames that wait for one viewer: about one second
	burst      = 24                   // packets at once
	burstPause = 2 * time.Millisecond // about 110 Mbps
	reports    = time.Second          // how often a viewer learns the time of the stream
	setupTime  = 15 * time.Second     // until the connection stands
	repeatable = 512                  // packets that can be sent again
	maxLateKey = 10 * time.Second     // without a key frame
	maxSources = 64                   // streams and reports that a browser may name; it needs a handful
	sourceSize = 100_000              // bytes that wait for each of them
)

// Server holds all connections.
type Server struct {
	port *port
	mux  mux
	cert webrtc.Certificate
	log  logging.LoggerFactory
}

func NewServer() (*Server, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	cert, err := webrtc.GenerateCertificate(key)
	if err != nil {
		return nil, err
	}
	s := &Server{port: newPort(), cert: *cert, log: silent{}}
	s.mux = mux{webrtc.NewICEUDPMux(s.log.NewLogger("ice"), s.port)}
	return s, nil
}

func (s *Server) Close() {
	s.mux.Close()
	s.port.Close()
}

// Packet takes a datagram if it belongs to WebRTC. send is for the answers.
func (s *Server) Packet(d videolink.Datagram, send func(videolink.Datagram)) bool {
	return s.port.put(d, send)
}

// ErrOffer means that the browser cannot show the stream, or sent nonsense.
var ErrOffer = errors.New("the offer does not fit: H.264 video is needed")

// choose finds the H.264 variant of the offer that comes closest to the stream,
// and Opus. Browsers play more than they offer, so another profile is no obstacle.
func choose(offer *sdp.SessionDescription, v *av.Video) (video, audio *webrtc.RTPCodecParameters, err error) {
	best := -1
	for _, m := range offer.MediaDescriptions {
		names, params := map[string]string{}, map[string]string{}
		for _, a := range m.Attributes {
			id, rest, ok := strings.Cut(a.Value, " ")
			switch {
			case !ok:
			case a.Key == "rtpmap":
				names[id] = strings.ToLower(rest)
			case a.Key == "fmtp":
				params[id] = rest
			}
		}
		for _, id := range m.MediaName.Formats {
			pt, perr := strconv.ParseUint(id, 10, 7)
			if perr != nil {
				continue
			}
			switch {
			case m.MediaName.Media == "video" && names[id] == "h264/90000":
				list := map[string]string{}
				for x := range strings.SplitSeq(params[id], ";") {
					k, v, _ := strings.Cut(strings.TrimSpace(x), "=")
					list[strings.ToLower(k)] = strings.ToLower(v)
				}
				if list["packetization-mode"] != "1" {
					continue
				}
				score := 0
				switch profile := list["profile-level-id"]; {
				case strings.HasPrefix(profile, fmt.Sprintf("%02x%02x", v.Profile, v.Compat)):
					score = 3
				case strings.HasPrefix(profile, fmt.Sprintf("%02x", v.Profile)):
					score = 2
				case strings.HasPrefix(profile, "42e0"):
					score = 1
				}
				if score > best {
					best = score
					video = &webrtc.RTPCodecParameters{PayloadType: webrtc.PayloadType(pt), RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeH264, ClockRate: av.Clock,
						SDPFmtpLine: params[id], RTCPFeedback: []webrtc.RTCPFeedback{{Type: "nack"}, {Type: "nack", Parameter: "pli"}}}}
				}
			case m.MediaName.Media == "audio" && names[id] == "opus/48000/2" && audio == nil:
				audio = &webrtc.RTPCodecParameters{PayloadType: webrtc.PayloadType(pt), RTPCodecCapability: webrtc.RTPCodecCapability{MimeType: webrtc.MimeTypeOpus, ClockRate: opusClock, Channels: 2,
					SDPFmtpLine: "minptime=10;useinbandfec=1;stereo=1;sprop-stereo=1", RTCPFeedback: []webrtc.RTCPFeedback{{Type: "nack"}}}}
			}
		}
	}
	if video == nil {
		return nil, nil, ErrOffer
	}
	return video, audio, nil
}

// Viewer is one connection to a browser.
type Viewer struct {
	st    *Stream
	pc    *webrtc.PeerConnection
	port  *port
	name  string // that the browser shows to the port
	in    chan *frame
	video *track
	audio *track
	begun time.Time

	connected atomic.Bool
	bytes     atomic.Int64
	end       sync.Once
	done      chan struct{}
}

// Done is closed when the connection is over.
func (v *Viewer) Done() <-chan struct{} { return v.done }

// Connected reports whether the browser receives the stream now.
func (v *Viewer) Connected() bool { return v.connected.Load() }

// Sent returns the bytes sent since the last call.
func (v *Viewer) Sent() int64 { return v.bytes.Swap(0) }

func (v *Viewer) Close() {
	v.end.Do(func() {
		v.connected.Store(false)
		close(v.done)
		v.st.drop(v)
		go func() { // may wait for its own callbacks
			v.pc.Close()
			v.port.forget(v.name)
		}()
	})
}

// Watch answers the offer of a browser. addrs are the addresses of this
// server that the browser can reach.
func (s *Server) Watch(st *Stream, offer string, addrs []netip.AddrPort) (v *Viewer, answer string, err error) {
	defer func() { // the offer comes from a stranger, and other people's code reads it
		if r := recover(); r != nil {
			v, answer, err = nil, "", ErrOffer
		}
	}()
	var o sdp.SessionDescription
	if len(offer) > maxOffer || o.UnmarshalString(offer) != nil || len(o.MediaDescriptions) > 8 {
		return nil, "", ErrOffer
	}
	for _, m := range o.MediaDescriptions { // a channel for data could be opened thousands of times
		if k := m.MediaName.Media; k != "video" && k != "audio" {
			return nil, "", ErrOffer
		}
	}
	format, sound := st.format()
	if format == nil {
		return nil, "", ErrNoStream
	}
	video, audio, err := choose(&o, format)
	if err != nil {
		return nil, "", err
	}
	var me webrtc.MediaEngine
	if err := me.RegisterCodec(*video, webrtc.RTPCodecTypeVideo); err != nil {
		return nil, "", err
	}
	if audio != nil && sound {
		if err := me.RegisterCodec(*audio, webrtc.RTPCodecTypeAudio); err != nil {
			return nil, "", err
		}
	}
	var se webrtc.SettingEngine
	se.LoggerFactory = s.log
	// Not ICE lite, although the server has a public address: that would send
	// the stream to any address that a request pretends to come from.
	se.SetICEUDPMux(s.mux)
	name, secret := rand.Text(), rand.Text()
	se.SetICECredentials(name, secret)
	var watching atomic.Pointer[Viewer]
	var sources atomic.Int32
	se.BufferFactory = func(packetio.BufferPacketType, uint32) io.ReadWriteCloser {
		if sources.Add(1) > maxSources {
			if v := watching.Load(); v != nil {
				v.Close()
			}
		}
		b := buffer{packetio.NewBuffer()}
		b.SetLimitSize(sourceSize)
		return b
	}
	se.SetICEMulticastDNSMode(ice.MulticastDNSModeDisabled)
	se.SetNetworkTypes([]webrtc.NetworkType{webrtc.NetworkTypeUDP4, webrtc.NetworkTypeUDP6})
	se.SetICETimeouts(5*time.Second, 10*time.Second, 2*time.Second)
	again, err := nack.NewResponderInterceptor(nack.ResponderSize(repeatable), nack.DisableCopy()) // all viewers share the payloads
	if err != nil {
		return nil, "", err
	}
	var ir interceptor.Registry
	ir.Add(again)
	pc, err := webrtc.NewAPI(webrtc.WithMediaEngine(&me), webrtc.WithSettingEngine(se), webrtc.WithInterceptorRegistry(&ir)).
		NewPeerConnection(webrtc.Configuration{Certificates: []webrtc.Certificate{s.cert}, BundlePolicy: webrtc.BundlePolicyMaxBundle})
	if err != nil {
		return nil, "", err
	}
	s.port.invite(name)
	v = &Viewer{st: st, pc: pc, port: s.port, name: name, in: make(chan *frame, queue), begun: time.Now(), done: make(chan struct{})}
	watching.Store(v)
	defer func() {
		if err != nil {
			pc.Close()
			s.port.forget(name)
			v = nil
		}
	}()
	if err = pc.SetRemoteDescription(webrtc.SessionDescription{Type: webrtc.SDPTypeOffer, SDP: offer}); err != nil {
		return nil, "", errors.Join(ErrOffer, err)
	}
	add := func(kind webrtc.RTPCodecType, c *webrtc.RTPCodecParameters) (*track, error) {
		t := &track{kind: kind, codec: c, stream: st.name}
		sender, err := pc.AddTrack(t)
		if err == nil {
			go func() { // requests for lost packets
				b := make([]byte, 1500)
				for {
					if _, _, err := sender.Read(b); err != nil {
						return
					}
				}
			}()
		}
		return t, err
	}
	if v.video, err = add(webrtc.RTPCodecTypeVideo, video); err != nil {
		return nil, "", err
	}
	if audio != nil && sound {
		if v.audio, err = add(webrtc.RTPCodecTypeAudio, audio); err != nil {
			return nil, "", err
		}
	}
	pc.OnConnectionStateChange(func(x webrtc.PeerConnectionState) {
		switch x {
		case webrtc.PeerConnectionStateConnected:
			v.connected.Store(true)
		case webrtc.PeerConnectionStateFailed, webrtc.PeerConnectionStateClosed:
			v.Close()
		}
	})
	a, err := pc.CreateAnswer(nil)
	if err != nil {
		return nil, "", err
	}
	gathered := webrtc.GatheringCompletePromise(pc)
	if err = pc.SetLocalDescription(a); err != nil {
		return nil, "", err
	}
	select {
	case <-gathered:
	case <-time.After(3 * time.Second):
		return nil, "", errors.New("no answer from the network layer")
	}
	if answer, err = withAddresses(pc.LocalDescription().SDP, addrs); err != nil {
		return nil, "", err
	}
	st.add(v)
	go v.work()
	return v, answer, nil
}

// buffer has the form that Pion wants from other people's buffers.
type buffer struct{ *packetio.Buffer }

func (b buffer) Read(p []byte) (int, error) {
	n, _, err := b.Buffer.Read(p, nil)
	return n, err
}

func (b buffer) Write(p []byte) (int, error) { return b.Buffer.Write(p, nil) }

// withAddresses puts the real addresses of this server into the answer.
func withAddresses(text string, addrs []netip.AddrPort) (string, error) {
	var d sdp.SessionDescription
	if err := d.UnmarshalString(text); err != nil {
		return "", err
	}
	for i, m := range d.MediaDescriptions {
		list := m.Attributes[:0]
		for _, a := range m.Attributes {
			if a.Key != "candidate" && a.Key != "end-of-candidates" {
				list = append(list, a)
			}
		}
		if i == 0 { // the others share its connection
			for k, x := range addrs {
				list = append(list, sdp.Attribute{Key: "candidate", Value: fmt.Sprintf("%d 1 udp %d %s %d typ host", k+1, 2130706431-k*256, x.Addr(), x.Port())})
			}
			list = append(list, sdp.Attribute{Key: "end-of-candidates"})
		}
		m.Attributes = list
	}
	b, err := d.Marshal()
	return string(b), err
}

// track is what Pion needs to know about one kind of packets for one viewer.
type track struct {
	kind   webrtc.RTPCodecType
	codec  *webrtc.RTPCodecParameters
	stream string

	mu     sync.Mutex
	out    webrtc.TrackLocalWriter
	header rtp.Header
	count  uint32
	bytes  uint32
	last   *frame
}

func (t *track) ID() string                { return t.kind.String() }
func (t *track) RID() string               { return "" }
func (t *track) StreamID() string          { return t.stream }
func (t *track) Kind() webrtc.RTPCodecType { return t.kind }

func (t *track) Bind(c webrtc.TrackLocalContext) (webrtc.RTPCodecParameters, error) {
	for _, x := range c.CodecParameters() {
		if strings.EqualFold(x.MimeType, t.codec.MimeType) {
			t.mu.Lock()
			defer t.mu.Unlock()
			var b [2]byte
			rand.Read(b[:])
			t.header = rtp.Header{Version: 2, PayloadType: uint8(x.PayloadType), SSRC: uint32(c.SSRC()), SequenceNumber: uint16(b[0])<<8 | uint16(b[1])}
			t.out = c.WriteStream()
			return x, nil
		}
	}
	return webrtc.RTPCodecParameters{}, webrtc.ErrUnsupportedCodec
}

func (t *track) Unbind(webrtc.TrackLocalContext) error {
	t.mu.Lock()
	t.out = nil
	t.mu.Unlock()
	return nil
}

// write sends a frame, a few packets at a time.
func (t *track) write(f *frame, sent *atomic.Int64) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.out == nil {
		return nil
	}
	t.header.Timestamp = f.at
	for i, p := range f.payloads {
		if i > 0 && i%burst == 0 {
			time.Sleep(burstPause)
		}
		t.header.Marker = f.video && i == len(f.payloads)-1
		h := t.header // kept for a while, in case it has to be sent again
		n, err := t.out.WriteRTP(&h, p)
		if err != nil {
			return err
		}
		t.header.SequenceNumber++
		t.count++
		t.bytes += uint32(len(p))
		sent.Add(int64(n))
	}
	t.last = f
	return nil
}

// report tells at which time of day the last frame belongs. Browsers use it
// to play picture and sound together, although the sound arrives later.
func (t *track) report(clock func(pts int64) time.Time) rtcp.Packet {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil || t.out == nil {
		return nil
	}
	at := clock(t.last.pts)
	ntp := uint64(at.Unix()+2208988800)<<32 | uint64(at.Nanosecond())<<32/1e9
	return &rtcp.SenderReport{SSRC: t.header.SSRC, NTPTime: ntp, RTPTime: t.last.at, PacketCount: t.count, OctetCount: t.bytes}
}

// work sends the stream to one viewer.
func (v *Viewer) work() {
	defer v.Close()
	begun := false // with a key frame
	var next time.Time
	late := time.NewTimer(setupTime)
	defer late.Stop()
	for {
		select {
		case <-v.done:
			return
		case <-late.C:
			if !v.Connected() {
				return
			}
		case f := <-v.in:
			if f == nil { // the queue was full: go on with a key frame
				begun = false
				continue
			}
			if !v.Connected() {
				begun = false
				continue
			}
			t := v.audio
			if f.video {
				if t = v.video; !begun && !f.key {
					continue
				}
				begun = true
			}
			if t == nil || !begun {
				continue
			}
			if err := t.write(f, &v.bytes); err != nil {
				if errors.Is(err, io.ErrClosedPipe) {
					return
				}
				continue
			}
			if now := time.Now(); now.After(next) {
				next = now.Add(reports)
				var list []rtcp.Packet
				for _, t := range []*track{v.video, v.audio} {
					if t != nil {
						if r := t.report(v.st.clock); r != nil {
							list = append(list, r)
						}
					}
				}
				if len(list) > 0 {
					v.pc.WriteRTCP(list)
				}
			}
		}
	}
}

// silent drops the messages of Pion. They contain addresses of viewers.
type silent struct{}

func (silent) NewLogger(string) logging.LeveledLogger { return silent{} }
func (silent) Trace(string)                           {}
func (silent) Tracef(string, ...any)                  {}
func (silent) Debug(string)                           {}
func (silent) Debugf(string, ...any)                  {}
func (silent) Info(string)                            {}
func (silent) Infof(string, ...any)                   {}
func (silent) Warn(string)                            {}
func (silent) Warnf(string, ...any)                   {}
func (silent) Error(string)                           {}
func (silent) Errorf(string, ...any)                  {}
