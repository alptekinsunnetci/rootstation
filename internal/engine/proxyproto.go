package engine

import (
	"bytes"
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"
)

const (
	proxyPrefix     = "PROXY "
	proxyHeaderMax  = 107 // longest version 1 header, including CR LF
	proxyHeaderTime = 10 * time.Second
)

var (
	errProxyHeader = errors.New("invalid PROXY protocol header")
	errAddressFull = errors.New("too many connections from this address")
)

// proxyConn is a connection passed on by a TCP proxy that writes the real
// client address in front of the data (PROXY protocol, version 1). The header
// is read when the address or the data is first asked for, which happens in the
// goroutine of the connection, so a silent proxy does not hold up the others.
type proxyConn struct {
	net.Conn
	admit func(netip.Addr) (release func(), ok bool) // counts the real address

	once     sync.Once
	released sync.Once
	release  func()
	src, dst net.Addr // nil without header
	rest     []byte
	err      error
}

func (p *proxyConn) header() { p.once.Do(p.readHeader) }

func (p *proxyConn) readHeader() {
	p.Conn.SetReadDeadline(time.Now().Add(proxyHeaderTime))
	defer p.Conn.SetReadDeadline(time.Time{})
	buf, n := make([]byte, 512), 0
	for {
		k, err := p.Conn.Read(buf[n:])
		n += k
		// Neither TLS nor any HTTP method begins like this: such a connection has no header.
		if n > 0 && !strings.HasPrefix(proxyPrefix, string(buf[:min(n, len(proxyPrefix))])) {
			p.rest = buf[:n]
			break
		}
		if i := bytes.Index(buf[:n], []byte("\r\n")); i >= 0 && i+2 <= proxyHeaderMax {
			if p.src, p.dst, p.err = parseProxyHeader(string(buf[:i])); p.err != nil {
				return
			}
			p.rest = buf[i+2 : n]
			break
		}
		if n >= proxyHeaderMax {
			p.err = errProxyHeader
			return
		}
		if err != nil {
			p.err = err
			return
		}
	}
	ap, err := netip.ParseAddrPort(either(p.src, p.Conn.RemoteAddr()).String())
	if err != nil {
		p.err = err
		return
	}
	release, ok := p.admit(ap.Addr().Unmap())
	if !ok {
		p.err = errAddressFull
		return
	}
	p.release = release
}

// parseProxyHeader reads "PROXY TCP4 source destination sourceport destport".
func parseProxyHeader(s string) (src, dst net.Addr, err error) {
	if s == "PROXY UNKNOWN" || strings.HasPrefix(s, "PROXY UNKNOWN ") {
		return nil, nil, nil
	}
	f := strings.Split(s, " ")
	if len(f) != 6 || f[0] != "PROXY" || f[1] != "TCP4" && f[1] != "TCP6" {
		return nil, nil, errProxyHeader
	}
	addr := func(ip, port string) net.Addr {
		a, err := netip.ParseAddr(ip)
		if err != nil || a.Zone() != "" || a.Is4() != (f[1] == "TCP4") {
			return nil
		}
		ap, err := netip.ParseAddrPort(net.JoinHostPort(ip, port))
		if err != nil {
			return nil
		}
		return net.TCPAddrFromAddrPort(ap)
	}
	if src, dst = addr(f[2], f[4]), addr(f[3], f[5]); src == nil || dst == nil {
		return nil, nil, errProxyHeader
	}
	return src, dst, nil
}

func either(a, fallback net.Addr) net.Addr {
	if a != nil {
		return a
	}
	return fallback
}

func (p *proxyConn) RemoteAddr() net.Addr {
	p.header()
	return either(p.src, p.Conn.RemoteAddr())
}

func (p *proxyConn) LocalAddr() net.Addr {
	p.header()
	return either(p.dst, p.Conn.LocalAddr())
}

func (p *proxyConn) Read(b []byte) (int, error) {
	if p.header(); p.err != nil {
		return 0, p.err
	}
	if len(p.rest) > 0 {
		n := copy(b, p.rest)
		if p.rest = p.rest[n:]; len(p.rest) == 0 {
			p.rest = nil
		}
		return n, nil
	}
	return p.Conn.Read(b)
}

func (p *proxyConn) Close() error {
	err := p.Conn.Close() // also ends a header that is still being read
	p.once.Do(func() { p.err = net.ErrClosed })
	p.released.Do(func() {
		if p.release != nil {
			p.release()
		}
	})
	return err
}
