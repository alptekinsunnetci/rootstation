//go:build !linux

package engine

import (
	"net"
	"net/netip"
)

func askLocalAddr(*net.UDPConn)                {}
func localAddr([]byte) netip.Addr              { return netip.Addr{} }
func fromAddr(*net.UDPConn, netip.Addr) []byte { return nil }
func withSegments(oob []byte, _ int) []byte    { return oob }
func segmentsRefused(error) bool               { return true }
