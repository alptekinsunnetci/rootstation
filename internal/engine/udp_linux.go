package engine

import (
	"net"
	"net/netip"

	"golang.org/x/sys/unix"
)

// A server with several addresses has to answer from the one that was asked.

func control(u *net.UDPConn, f func(fd int)) {
	if c, err := u.SyscallConn(); err == nil {
		c.Control(func(fd uintptr) { f(int(fd)) })
	}
}

func askLocalAddr(u *net.UDPConn) {
	control(u, func(fd int) {
		unix.SetsockoptInt(fd, unix.IPPROTO_IP, unix.IP_PKTINFO, 1)
		unix.SetsockoptInt(fd, unix.IPPROTO_IPV6, unix.IPV6_RECVPKTINFO, 1)
	})
}

// localAddr finds the address of our side in the data that came with a datagram.
func localAddr(oob []byte) netip.Addr {
	list, _ := unix.ParseSocketControlMessage(oob)
	for _, m := range list {
		switch {
		case m.Header.Level == unix.IPPROTO_IP && m.Header.Type == unix.IP_PKTINFO && len(m.Data) >= 12:
			return netip.AddrFrom4([4]byte(m.Data[8:12]))
		case m.Header.Level == unix.IPPROTO_IPV6 && m.Header.Type == unix.IPV6_PKTINFO && len(m.Data) >= 16:
			return netip.AddrFrom16([16]byte(m.Data[:16])).Unmap()
		}
	}
	return netip.Addr{}
}

func fromAddr(u *net.UDPConn, a netip.Addr) []byte {
	if !a.IsValid() || a.IsUnspecified() {
		return nil
	}
	if l := u.LocalAddr().(*net.UDPAddr).AddrPort().Addr(); l.Is4() {
		if !a.Is4() {
			return nil
		}
		return unix.PktInfo4(&unix.Inet4Pktinfo{Spec_dst: a.As4()})
	}
	return unix.PktInfo6(&unix.Inet6Pktinfo{Addr: a.As16()})
}
