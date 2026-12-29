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
	maxClients = 1000
	silent     = time.Minute // after that a client is forgotten
)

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
		full := len(clients) >= maxClients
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
			mu.Unlock()
			go func() {
				defer func() {
					c.Close()
					mu.Lock()
					delete(clients, from)
					mu.Unlock()
				}()
				b := make([]byte, 4096)
				for {
					c.SetReadDeadline(time.Now().Add(silent))
					n, err := c.Read(b)
					if ne := net.Error(nil); errors.As(err, &ne) && ne.Timeout() || errors.Is(err, net.ErrClosed) {
						return
					}
					if err != nil { // nobody listens at the target
						time.Sleep(10 * time.Millisecond)
						continue
					}
					u.WriteToUDPAddrPort(b[:n], from)
				}
			}()
		}
		h := DatagramHeader(from, local)
		copy(b[128-len(h):], h)
		c.Write(b[128-len(h) : 128+n])
	}
}
