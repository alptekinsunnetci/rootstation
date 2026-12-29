package forward

import (
	"encoding/binary"
	"errors"
	"net"
	"net/netip"
	"sync"
	"time"
)

const (
	maxClients = 4000
	maxFromOne = 200             // of them from one address; many viewers can share one
	silent     = time.Minute     // after that a client is forgotten
	unanswered = 5 * time.Second // the same, while the target has never answered
)

// origin is what one customer of a provider has: an IPv4 address or an IPv6 /64.
func origin(a netip.Addr) netip.Addr {
	if a = a.Unmap(); a.Is6() {
		p, _ := a.WithZone("").Prefix(64)
		return p.Addr()
	}
	return a
}

// DatagramHeader stands in front of every datagram (PROXY protocol, version 2).
func DatagramHeader(src, dst netip.AddrPort) []byte {
	s, d := src.Addr().Unmap().WithZone(""), dst.Addr().Unmap().WithZone("")
	b := []byte("\r\n\r\n\x00\r\nQUIT\n\x21\x12\x00\x0c")
	if !s.Is4() || !d.Is4() {
		b[13], b[15] = 0x22, 36
		x, y := s.As16(), d.As16()
		b = append(append(b, x[:]...), y[:]...)
	} else {
		b = append(append(b, s.AsSlice()...), d.AsSlice()...)
	}
	return binary.BigEndian.AppendUint16(binary.BigEndian.AppendUint16(b, src.Port()), dst.Port())
}

// ServeUDP passes datagrams on to target and the answers back until u is closed.
func ServeUDP(u *net.UDPConn, target string) error {
	u.SetReadBuffer(4 << 20)
	u.SetWriteBuffer(1 << 20)
	local := u.LocalAddr().(*net.UDPAddr).AddrPort()
	var mu sync.Mutex
	clients := map[netip.AddrPort]net.Conn{}
	count := map[netip.Addr]int{}
	defer func() {
		mu.Lock()
		defer mu.Unlock()
		for _, c := range clients {
			c.Close()
		}
	}()
	b := make([]byte, 4096)
	for {
		n, from, err := u.ReadFromUDPAddrPort(b[128:])
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil { // Windows tells here that a client is gone
			continue
		}
		mu.Lock()
		c := clients[from]
		full := len(clients) >= maxClients || c == nil && count[origin(from.Addr())] >= maxFromOne
		mu.Unlock()
		if c == nil {
			if full {
				continue
			}
			if c, err = net.Dial("udp", target); err != nil {
				continue
			}
			c.(*net.UDPConn).SetWriteBuffer(1 << 20)
			mu.Lock()
			clients[from] = c
			count[origin(from.Addr())]++
			mu.Unlock()
			go func() {
				defer func() {
					c.Close()
					mu.Lock()
					delete(clients, from)
					if k := origin(from.Addr()); count[k] > 1 {
						count[k]--
					} else {
						delete(count, k)
					}
					mu.Unlock()
				}()
				b := make([]byte, 4096)
				wait := unanswered
				end := time.Now().Add(wait)
				for {
					c.SetReadDeadline(end)
					n, err := c.Read(b)
					if ne := net.Error(nil); errors.As(err, &ne) && ne.Timeout() || errors.Is(err, net.ErrClosed) {
						return
					}
					if err != nil { // nobody listens at the target
						time.Sleep(10 * time.Millisecond)
						continue
					}
					wait = silent
					end = time.Now().Add(wait)
					u.WriteToUDPAddrPort(b[:n], from)
				}
			}()
		}
		h := DatagramHeader(from, local)
		copy(b[128-len(h):], h)
		c.Write(b[128-len(h) : 128+n])
	}
}
