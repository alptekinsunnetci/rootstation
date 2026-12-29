//go:build !linux

package engine

import (
	"net"
	"net/netip"
)

func askLocalAddr(*net.UDPConn)                {}
func localAddr([]byte) netip.Addr              { return netip.Addr{} }
func fromAddr(*net.UDPConn, netip.Addr) []byte { return nil }
