package realtime

import (
	"encoding/binary"
	"net"
	"net/netip"
	"os"
	"sync"
	"time"

	"github.com/pion/ice/v4"

	"rootstation.com/broadcast-server/internal/videolink"
)

const (
	waiting = 4096 // datagrams from viewers
	maxWays = 20_000
)

// Way is how a datagram gets back to a viewer.
type Way struct {
	videolink.Datagram // addresses only
	Send               func(videolink.Datagram)
}

// port looks like a UDP socket to Pion. The datagrams come from the engine.
type port struct {
	in   chan packet
	done chan struct{}
	once sync.Once

	mu        sync.Mutex
	ways, old map[netip.AddrPort]Way // by viewer; old ones are forgotten when they are not used
}

type packet struct {
	from netip.AddrPort
	data []byte
}

func newPort() *port {
	return &port{in: make(chan packet, waiting), done: make(chan struct{}), ways: map[netip.AddrPort]Way{}}
}

func (p *port) way(a netip.AddrPort) (Way, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.ways[a]
	if !ok {
		if w, ok = p.old[a]; ok {
			p.keep(a, w)
		}
	}
	return w, ok
}

func (p *port) keep(a netip.AddrPort, w Way) {
	if len(p.ways) >= maxWays { // addresses are cheap to invent
		p.old, p.ways = p.ways, map[netip.AddrPort]Way{}
	}
	p.ways[a] = w
}

// isSTUN recognises the first packet of a viewer. SRT, which shares the port,
// has a message number there.
func isSTUN(b []byte) bool {
	return len(b) >= 20 && b[0] < 4 && binary.BigEndian.Uint32(b[4:]) == 0x2112A442
}

// put takes a datagram if it belongs to WebRTC.
func (p *port) put(d videolink.Datagram, send func(videolink.Datagram)) bool {
	if isSTUN(d.Data) {
		p.mu.Lock()
		p.keep(d.Client, Way{videolink.Datagram{Peer: d.Peer, Client: d.Client, Server: d.Server}, send})
		p.mu.Unlock()
	} else if _, ok := p.way(d.Client); !ok {
		return false
	}
	select {
	case p.in <- packet{d.Client, append([]byte(nil), d.Data...)}:
	default: // like a full buffer of the system
	}
	return true
}

func (p *port) ReadFrom(b []byte) (int, net.Addr, error) {
	select {
	case x := <-p.in:
		return copy(b, x.data), net.UDPAddrFromAddrPort(x.from), nil
	case <-p.done:
		return 0, nil, net.ErrClosed
	}
}

func (p *port) WriteTo(b []byte, to net.Addr) (int, error) {
	a, ok := to.(*net.UDPAddr)
	if !ok {
		return 0, os.ErrInvalid
	}
	x := a.AddrPort()
	if w, ok := p.way(netip.AddrPortFrom(x.Addr().Unmap(), x.Port())); ok {
		w.Data = b
		w.Send(w.Datagram)
	}
	return len(b), nil
}

func (p *port) Close() error                     { p.once.Do(func() { close(p.done) }); return nil }
func (p *port) LocalAddr() net.Addr              { return stand4 }
func (p *port) SetDeadline(time.Time) error      { return nil }
func (p *port) SetReadDeadline(time.Time) error  { return nil }
func (p *port) SetWriteDeadline(time.Time) error { return nil }

// The addresses of the server differ from viewer to viewer. Pion only sees
// these; the answer to the viewer gets the right ones.
var (
	stand4 = &net.UDPAddr{IP: net.IPv4(192, 0, 2, 1), Port: 9}
	stand6 = &net.UDPAddr{IP: net.ParseIP("2001:db8::1"), Port: 9}
)

type mux struct{ ice.UDPMux }

func (mux) GetListenAddresses() []net.Addr { return []net.Addr{stand4, stand6} }
