package engine

import (
	"bufio"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
)

func TestParseProxyHeader(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]string{
		"PROXY TCP4 203.0.113.7 10.0.0.1 51234 443":    "203.0.113.7:51234 10.0.0.1:443",
		"PROXY TCP6 2001:db8::7 2001:db8::1 51234 443": "[2001:db8::7]:51234 [2001:db8::1]:443",
		"PROXY UNKNOWN":                                  "none",
		"PROXY UNKNOWN ffff::1 ffff::2 1 2":              "none",
		"PROXY TCP4 2001:db8::7 10.0.0.1 1 2":            "error",
		"PROXY TCP6 203.0.113.7 10.0.0.1 1 2":            "error",
		"PROXY TCP6 fe80::1%eth0 fe80::2 1 2":            "error",
		"PROXY TCP4 203.0.113.7 10.0.0.1 1 99999":        "error",
		"PROXY TCP4 203.0.113.7 10.0.0.1 1":              "error",
		"PROXY TCP4 203.0.113.7 10.0.0.1 1 2 3":          "error",
		"PROXY  TCP4 203.0.113.7 10.0.0.1 1 2":           "error",
		"PROXY UDP4 203.0.113.7 10.0.0.1 1 2":            "error",
		"PROXY UNKNOWNX":                                 "error",
		"PROXY TCP4 203.0.113.7\n 10.0.0.1 51234 443":    "error",
		"PROXY TCP4 203.0.113.7 10.0.0.1 51234 443 \x00": "error",
	} {
		src, dst, err := parseProxyHeader(s)
		got := "none"
		if err != nil {
			got = "error"
		} else if src != nil {
			got = src.String() + " " + dst.String()
		}
		if got != want {
			t.Errorf("%q: %s, want %s", s, got, want)
		}
	}
}

func TestProxyProtocol(t *testing.T) {
	t.Parallel()
	panel := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, r.Header.Get("X-Forwarded-For"))
	}))
	t.Cleanup(panel.Close)
	cert, key, pool := selfSigned(t, "panel.test.local")
	start := func(proxies ...string) string {
		s := baseSnapshot()
		s.TLS = config.TLS{PanelDomain: "panel.test.local"}
		e := startEngine(t, s, func(c *config.Engine) {
			c.TLS = config.TLSPorts{Listen: []string{"127.0.0.1:0"}, CertFile: cert, KeyFile: key}
			c.ProxyProtocol = proxies
			c.PanelUpstream = strings.TrimPrefix(panel.URL, "http://")
			c.MaxPerAddress = 2
		})
		return e.tlsAddrs[0].String()
	}
	// ask sends the parts, then a request over TLS, and returns the address the panel is told.
	ask := func(addr string, parts ...string) (string, net.Conn) {
		t.Helper()
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { c.Close() })
		c.SetDeadline(time.Now().Add(20 * time.Second))
		for i, p := range parts {
			if i > 0 {
				time.Sleep(50 * time.Millisecond)
			}
			io.WriteString(c, p)
		}
		tc := tls.Client(c, &tls.Config{RootCAs: pool, ServerName: "panel.test.local"})
		if err := tc.Handshake(); err != nil {
			return "refused", c
		}
		io.WriteString(tc, "GET / HTTP/1.1\r\nHost: panel.test.local\r\nX-Forwarded-For: 198.51.100.99\r\n\r\n")
		r, err := http.ReadResponse(bufio.NewReader(tc), nil)
		if err != nil {
			return "refused", c
		}
		b, _ := io.ReadAll(r.Body)
		return string(b), c
	}
	const head = "PROXY TCP4 203.0.113.7 10.0.0.1 51234 443\r\n"

	addr := start("127.0.0.0/8")
	for want, parts := range map[string][]string{
		"203.0.113.8": {"PROXY TCP4 203.0.113.8 10.0.0.1 51234 443\r\n"},
		"203.0.113.9": {"PRO", "XY TCP4 203.0.113.9 10.0.0.1 512", "34 443\r", "\n"},
		"127.0.0.1":   nil,
	} {
		if got, _ := ask(addr, parts...); got != want {
			t.Errorf("%q: address %s, want %s", parts, got, want)
		}
	}
	for _, bad := range []string{
		"PROXY TCP4 nonsense\r\n",
		"PROXY " + strings.Repeat("x", 200) + "\r\n",
		head + head, // the second one was written by the client itself
	} {
		if got, _ := ask(addr, bad); got != "refused" {
			t.Errorf("%q was accepted: %s", bad, got)
		}
	}
	// The limit counts the real address, and a closed connection makes room.
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		_, first := ask(addr, head)
		second, _ := ask(addr, head)
		if second != "203.0.113.7" && time.Now().Before(end) {
			first.Close()
			continue // the refused attempts above may still count for a moment
		}
		if third, _ := ask(addr, head); second != "203.0.113.7" || third != "refused" {
			t.Fatal("limit per address:", second, third)
		}
		first.Close()
		break
	}
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if got, _ := ask(addr, head); got == "203.0.113.7" {
			break
		}
		if time.Now().After(end) {
			t.Fatal("a closed connection still counts")
		}
	}

	// Nobody else can claim an address.
	for _, proxies := range [][]string{nil, {"192.0.2.0/24"}} {
		if got, _ := ask(start(proxies...), head); got != "refused" {
			t.Errorf("proxies %v: header of a stranger accepted: %s", proxies, got)
		}
	}
}

// Encoders and listeners on the port without TLS.
func TestProxyProtocolPlain(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), func(c *config.Engine) { c.ProxyProtocol = []string{"127.0.0.0/8"} })
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1) // an encoder without the header works, too
	c, err := net.Dial("tcp", e.addrs[0].String())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	io.WriteString(c, "PROXY TCP4 203.0.113.7 10.0.0.1 51234 8000\r\nGET /radyo1/canli HTTP/1.1\r\nHost: x\r\n\r\n")
	r, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil || r.StatusCode != 200 {
		t.Fatal(err, r)
	}
	if _, err := io.ReadFull(r.Body, make([]byte, 50000)); err != nil {
		t.Fatal(err)
	}
	m := e.lookup("/radyo1/canli")
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.listeners) != 1 {
		t.Fatal("listeners:", len(m.listeners))
	}
	for l := range m.listeners {
		if l.access.SrcIP != "203.0.113.7" || l.access.SrcPort != 51234 || l.access.DstIP != "10.0.0.1" || l.access.DstPort != 8000 {
			t.Fatalf("%+v", l.access)
		}
	}
}

func TestSilentProxy(t *testing.T) {
	t.Parallel()
	a, b := net.Pipe()
	defer a.Close()
	p := &proxyConn{Conn: b}
	done := make(chan struct{})
	go func() { p.RemoteAddr(); close(done) }()
	time.Sleep(20 * time.Millisecond)
	p.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("closing does not end the wait for the header")
	}
}
