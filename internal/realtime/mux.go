package realtime

import (
	"bytes"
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
	maxWays = 16   // addresses of one viewer; a telephone changes its network now and then
)

// Way is how a datagram gets back to a viewer.
type Way struct {
	videolink.Datagram // addresses only
	Send               func(videolink.Datagram)
	user               *user
}

// port looks like a UDP socket to Pion. The datagrams come from the engine.
type port struct {
	in   chan packet
	done chan struct{}
	once sync.Once

	mu    sync.Mutex
	users map[string]*user // by the name that we have given to a viewer
	ways  map[netip.AddrPort]Way
}

// user is a viewer who may send us datagrams.
type user struct {
	addrs []netip.AddrPort
}

type packet struct {
	from netip.AddrPort
	data []byte
}

func newPort() *port {
	return &port{in: make(chan packet, waiting), done: make(chan struct{}), users: map[string]*user{}, ways: map[netip.AddrPort]Way{}}
}

func (p *port) way(a netip.AddrPort) (Way, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	w, ok := p.ways[a]
	return w, ok
}

func (p *port) invite(name string) {
	p.mu.Lock()
	p.users[name] = &user{}
	p.mu.Unlock()
}

func (p *port) forget(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	u := p.users[name]
	if u == nil {
		return
	}
	delete(p.users, name)
	for _, a := range u.addrs {
		delete(p.ways, a)
	}
}

// greet notes the address of a viewer who shows the name that we gave him.
func (p *port) greet(name string, a netip.AddrPort, w Way) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	u := p.users[name]
	if u == nil {
		return false
	}
	old, known := p.ways[a]
	switch {
	case known && old.user != u: // nobody takes over the address of another viewer
		return true
	case !known && len(u.addrs) >= maxWays:
		return false
	case !known:
		u.addrs = append(u.addrs, a)
	}
	w.user = u
	p.ways[a] = w
	return true
}

const (
	stunRequest = 1
	stunUser    = 6
)

// isSTUN recognises the packets that look for a way. SRT, which shares the
// port, has a message number there.
func isSTUN(b []byte) bool {
	return len(b) >= 20 && b[0] < 4 && binary.BigEndian.Uint32(b[4:]) == 0x2112A442
}

// calledUser is the name in a STUN request, up to the colon: the part that
// comes from us.
func calledUser(b []byte) string {
	for b = b[20:]; len(b) >= 4; {
		kind, n := binary.BigEndian.Uint16(b), int(binary.BigEndian.Uint16(b[2:]))
		if b = b[4:]; n > len(b) {
			break
		}
		if kind == stunUser {
			name, _, _ := bytes.Cut(b[:n], []byte(":"))
			return string(name)
		}
		b = b[min((n+3)&^3, len(b)):]
	}
	return ""
}

// put takes a datagram if it belongs to WebRTC.
func (p *port) put(d videolink.Datagram, send func(videolink.Datagram)) bool {
	b := d.Data
	switch {
	case isSTUN(b) && binary.BigEndian.Uint16(b) == stunRequest:
		if !p.greet(calledUser(b), d.Client, Way{Datagram: videolink.Datagram{Peer: d.Peer, Client: d.Client, Server: d.Server}, Send: send}) {
			return true // of nobody
		}
	case len(b) >= 2 && b[0]&0xC0 == 0x80 && (b[1] < 192 || b[1] > 223):
		return false // RTP: viewers send no pictures, only reports about ours
	default:
		if _, ok := p.way(d.Client); !ok {
			return false
		}
	}
	select {
	case p.in <- packet{d.Client, append([]byte(nil), b...)}:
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
