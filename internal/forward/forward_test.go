package forward

import (
	"bufio"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"
)

func TestHeader(t *testing.T) {
	ap := netip.MustParseAddrPort
	for _, c := range [][3]string{
		{"203.0.113.7:51234", "192.0.2.1:443", "PROXY TCP4 203.0.113.7 192.0.2.1 51234 443\r\n"},
		{"[::ffff:203.0.113.7]:51234", "192.0.2.1:443", "PROXY TCP4 203.0.113.7 192.0.2.1 51234 443\r\n"},
		{"[2001:db8::7]:1", "[2001:db8::1]:443", "PROXY TCP6 2001:db8::7 2001:db8::1 1 443\r\n"},
		{"[fe80::7%eth0]:1", "[fe80::1%eth0]:443", "PROXY TCP6 fe80::7 fe80::1 1 443\r\n"},
		{"203.0.113.7:1", "[2001:db8::1]:443", "PROXY UNKNOWN\r\n"},
	} {
		if got := Header(ap(c[0]), ap(c[1])); got != c[2] {
			t.Errorf("%s: %q", c[0], got)
		}
	}
}

func isTimeout(err error) bool {
	ne, ok := err.(net.Error)
	return ok && ne.Timeout()
}

func listen(t *testing.T) net.Listener {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	return ln
}

func TestServe(t *testing.T) {
	target, front := listen(t), listen(t)
	go Serve(front, target.Addr().String())
	dial := func() (client net.Conn, server net.Conn, in *bufio.Reader) {
		client, err := net.Dial("tcp", front.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		server, err = target.Accept()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { client.Close(); server.Close() })
		client.SetDeadline(time.Now().Add(20 * time.Second))
		server.SetDeadline(time.Now().Add(20 * time.Second))
		in = bufio.NewReader(server)
		want := Header(client.LocalAddr().(*net.TCPAddr).AddrPort(), front.Addr().(*net.TCPAddr).AddrPort())
		if got, err := in.ReadString('\n'); got != want {
			t.Fatalf("header %q, want %q (%v)", got, want, err)
		}
		return
	}

	// Data in both directions; a client that has sent everything still gets its answer.
	client, server, in := dial()
	question, answer := strings.Repeat("soru", 100000), strings.Repeat("cevap", 100000)
	go func(c net.Conn) { io.WriteString(c, question); c.(*net.TCPConn).CloseWrite() }(client)
	if b, err := io.ReadAll(in); err != nil || string(b) != question {
		t.Fatal("question:", len(b), err)
	}
	go func(c net.Conn) { io.WriteString(c, answer); c.Close() }(server)
	if b, err := io.ReadAll(client); err != nil || string(b) != answer {
		t.Fatal("answer:", len(b), err)
	}

	// When a listener leaves, the target notices.
	client, server, _ = dial()
	client.Close()
	for {
		if _, err := server.Write(make([]byte, 1000)); err != nil {
			if isTimeout(err) {
				t.Fatal("the target still sends to a client that is gone")
			}
			break
		}
	}

	// When the target ends the connection, the client notices.
	client, server, _ = dial()
	server.Close()
	if _, err := client.Read(make([]byte, 1)); err == nil || isTimeout(err) {
		t.Fatal("the client was not told")
	}
}

func TestServeUDP(t *testing.T) {
	open := func() *net.UDPConn {
		u, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { u.Close() })
		u.SetDeadline(time.Now().Add(10 * time.Second))
		return u
	}
	target, front := open(), open()
	go ServeUDP(front, target.LocalAddr().String())
	var from [2]netip.AddrPort
	b := make([]byte, 2000)
	for i := range 2 {
		c := open()
		c.WriteToUDP([]byte("soru"), front.LocalAddr().(*net.UDPAddr))
		n, via, err := target.ReadFromUDPAddrPort(b)
		want := string(DatagramHeader(c.LocalAddr().(*net.UDPAddr).AddrPort(), front.LocalAddr().(*net.UDPAddr).AddrPort())) + "soru"
		if err != nil || string(b[:n]) != want {
			t.Fatalf("%q, want %q: %v", b[:n], want, err)
		}
		from[i] = via
		target.WriteToUDPAddrPort([]byte("cevap"), via)
		if n, err := c.Read(b); err != nil || string(b[:n]) != "cevap" {
			t.Fatal(string(b[:n]), err)
		}
	}
	if from[0] == from[1] {
		t.Error("two clients look the same")
	}
}

// One address must not take all places.
func TestManyPorts(t *testing.T) {
	open := func() *net.UDPConn {
		u, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { u.Close() })
		return u
	}
	target, front := open(), open()
	target.SetReadBuffer(4 << 20)
	go ServeUDP(front, target.LocalAddr().String())
	for range maxFromOne + 50 {
		open().WriteToUDP([]byte("x"), front.LocalAddr().(*net.UDPAddr))
		time.Sleep(time.Millisecond)
	}
	from := map[netip.AddrPort]bool{}
	b := make([]byte, 2000)
	target.SetReadDeadline(time.Now().Add(time.Second))
	for {
		_, a, err := target.ReadFromUDPAddrPort(b)
		if err != nil {
			break
		}
		from[a] = true
	}
	if len(from) != maxFromOne {
		t.Error(len(from), "clients of one address")
	}
	// Those that never got an answer make room soon.
	time.Sleep(unanswered)
	open().WriteToUDP([]byte("yeni"), front.LocalAddr().(*net.UDPAddr))
	target.SetReadDeadline(time.Now().Add(2 * time.Second))
	if n, _, err := target.ReadFromUDPAddrPort(b); err != nil || !strings.HasSuffix(string(b[:n]), "yeni") {
		t.Error("no room after a while:", err)
	}
	if origin(netip.MustParseAddr("2001:db8::1")) != origin(netip.MustParseAddr("2001:db8::ffff:1")) {
		t.Error("addresses of one IPv6 line count apart")
	}
}
