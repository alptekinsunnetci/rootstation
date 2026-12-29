package engine

import (
	"encoding/binary"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"path/filepath"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/videolink"
)

// SRT runs over UDP. The engine only passes its datagrams on to the video
// service, which speaks the protocol. What does not fit is dropped: encoders
// send it again.

type srtPort struct {
	e *Engine
	u *net.UDPConn

	mu     sync.Mutex // of the connection to the video service
	link   net.Conn
	retry  time.Time
	closed bool
}

func (e *Engine) listenSRT(addr string) (*srtPort, error) {
	a, err := net.ResolveUDPAddr("udp", addr)
	if err != nil {
		return nil, err
	}
	u, err := net.ListenUDP("udp", a)
	if err != nil {
		return nil, err
	}
	u.SetReadBuffer(4 << 20) // the system may allow less
	u.SetWriteBuffer(1 << 20)
	askLocalAddr(u)
	p := &srtPort{e: e, u: u}
	go p.read()
	return p, nil
}

func (p *srtPort) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.u.Close()
	if p.link != nil {
		p.link.Close()
	}
}

func (p *srtPort) read() {
	b, oob := make([]byte, 2048), make([]byte, 128)
	port := uint16(p.u.LocalAddr().(*net.UDPAddr).Port)
	var frame []byte
	for {
		n, k, _, from, err := p.u.ReadMsgUDPAddrPort(b, oob)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(time.Millisecond)
			continue
		}
		from = netip.AddrPortFrom(from.Addr().Unmap(), from.Port())
		d := videolink.Datagram{Peer: from, Client: from, Server: netip.AddrPortFrom(localAddr(oob[:k]), port), Data: b[:n]}
		if !d.Server.IsValid() {
			d.Server = netip.AddrPortFrom(p.u.LocalAddr().(*net.UDPAddr).AddrPort().Addr().Unmap(), port)
		}
		for _, x := range p.e.cfg.Senders {
			if x.Contains(from.Addr()) {
				if src, dst, rest, ok := proxyDatagram(d.Data); ok {
					d.Client, d.Server, d.Data = src, dst, rest
				}
				break
			}
		}
		if len(d.Data) < 16 || binary.BigEndian.Uint32(d.Data[12:]) == 0 && p.e.blocked(d.Client.Addr()) { // only when it connects
			continue
		}
		frame = videolink.AppendDatagram(frame[:0], d)
		p.pass(frame)
	}
}

func (p *srtPort) pass(b []byte) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.link == nil {
		now := time.Now()
		if p.closed || now.Before(p.retry) {
			return
		}
		c, err := net.DialTimeout("unix", filepath.Join(p.e.cfg.VideoDir, videolink.SRTSocket), time.Second)
		if err != nil {
			p.retry = now.Add(2 * time.Second)
			slog.Warn("video service not reachable", "err", err)
			return
		}
		p.link = c
		go p.answers(c)
	}
	p.link.SetWriteDeadline(time.Now().Add(time.Second))
	if _, err := p.link.Write(b); err != nil {
		p.link.Close()
		p.link = nil
	}
}

func (p *srtPort) answers(c net.Conn) {
	r := videolink.DatagramReader(c)
	for {
		d, err := videolink.ReadDatagram(r)
		if err != nil {
			break
		}
		// From the address that the encoder has reached; behind a proxy it is not ours.
		var oob []byte
		if d.Peer == d.Client {
			oob = fromAddr(p.u, d.Server.Addr())
		}
		if _, _, err := p.u.WriteMsgUDPAddrPort(d.Data, oob, d.Peer); err != nil && oob != nil {
			p.u.WriteToUDPAddrPort(d.Data, d.Peer)
		}
	}
	c.Close()
	p.mu.Lock()
	if p.link == c {
		p.link = nil
	}
	p.mu.Unlock()
}

const proxySignature = "\r\n\r\n\x00\r\nQUIT\n"

// proxyDatagram takes the header of a proxy (PROXY protocol, version 2) off a datagram.
func proxyDatagram(b []byte) (src, dst netip.AddrPort, rest []byte, ok bool) {
	if len(b) < 16 || string(b[:12]) != proxySignature || b[12] != 0x21 {
		return
	}
	n, size := int(binary.BigEndian.Uint16(b[14:])), 4
	switch b[13] {
	case 0x12:
	case 0x22:
		size = 16
	default:
		return
	}
	if n < 2*size+4 || len(b) < 16+n {
		return
	}
	h := b[16:]
	s, _ := netip.AddrFromSlice(h[:size])
	d, _ := netip.AddrFromSlice(h[size : 2*size])
	return netip.AddrPortFrom(s.Unmap(), binary.BigEndian.Uint16(h[2*size:])), netip.AddrPortFrom(d.Unmap(), binary.BigEndian.Uint16(h[2*size+2:])), b[16+n:], true
}
