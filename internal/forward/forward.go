// Package forward passes TCP connections on and tells the target the address of
// the client (PROXY protocol, version 1). Docker Desktop hides that address from
// containers; a forwarder outside of Docker still sees it.
package forward

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"time"
)

const (
	maxConnections = 20000
	dialTimeout    = 5 * time.Second
	lingerTime     = 10 * time.Second // for the last bytes of a client after the target has closed
)

// Header is the line in front of the data.
func Header(src, dst netip.AddrPort) string {
	s, d, family := src.Addr().Unmap().WithZone(""), dst.Addr().Unmap().WithZone(""), "TCP4"
	if s.Is4() != d.Is4() {
		return "PROXY UNKNOWN\r\n"
	}
	if s.Is6() {
		family = "TCP6"
	}
	return fmt.Sprintf("PROXY %s %s %s %d %d\r\n", family, s, d, src.Port(), dst.Port())
}

// Serve passes every connection of ln on to target until ln is closed.
func Serve(ln net.Listener, target string) error {
	slots := make(chan struct{}, maxConnections)
	for {
		c, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return nil
		}
		if err != nil { // for example a client that is already gone, or no memory for a moment
			time.Sleep(10 * time.Millisecond)
			continue
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				pass(c.(*net.TCPConn), target)
			}()
		default:
			c.Close()
		}
	}
}

func pass(client *net.TCPConn, target string) {
	defer client.Close()
	c, err := net.DialTimeout("tcp", target, dialTimeout)
	if err != nil {
		return
	}
	server := c.(*net.TCPConn)
	defer server.Close()
	src, dst := client.RemoteAddr().(*net.TCPAddr).AddrPort(), client.LocalAddr().(*net.TCPAddr).AddrPort()
	if _, err := io.WriteString(server, Header(src, dst)); err != nil {
		return
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := io.Copy(server, client); err != nil {
			server.Close() // the client is gone, or the time below is over
			return
		}
		server.CloseWrite()
	}()
	if _, err := io.Copy(client, server); err != nil {
		client.Close()
	} else {
		client.CloseWrite()
		client.SetReadDeadline(time.Now().Add(lingerTime))
	}
	<-done
}
