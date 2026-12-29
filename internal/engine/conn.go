package engine

import (
	"bytes"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/auth"
)

const maxRequestLine = 8 << 10

// clientConn repairs the request line of old encoders before net/http sees it.
// After a hijack the raw TCP connection is taken out again, so that audio
// writes can use writev.
type clientConn struct {
	net.Conn
	tcp     *net.TCPConn
	pending []byte
	checked bool
	release func()
	rtmp    func(c net.Conn, first []byte, secure bool) // nil on plain ports
}

func (c *clientConn) Close() error {
	err := c.Conn.Close()
	c.release()
	return err
}

func (c *clientConn) Read(p []byte) (int, error) {
	if !c.checked {
		if err := c.readFirstLine(); err != nil {
			return 0, err
		}
	}
	if len(c.pending) > 0 {
		n := copy(p, c.pending)
		if c.pending = c.pending[n:]; len(c.pending) == 0 {
			c.pending = nil
		}
		return n, nil
	}
	return c.Conn.Read(p)
}

func (c *clientConn) readFirstLine() error {
	buf := make([]byte, 0, 1024)
	for {
		if len(buf) == cap(buf) {
			buf = append(buf, 0)[:len(buf)]
		}
		n, err := c.Conn.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		// RTMP begins with this byte and no HTTP request does. So encoders of
		// video can use the encrypted port, too, and need no port of their own.
		// The connection is served right here; net/http only sees its end.
		if n > 0 && len(buf) == n && buf[0] == 3 && c.rtmp != nil {
			c.Conn.SetDeadline(time.Time{})
			c.rtmp(c.Conn, buf, true)
			return io.EOF
		}
		if i := bytes.IndexByte(buf[len(buf)-n:], '\n'); i >= 0 {
			i += len(buf) - n
			c.pending = append(fixRequestLine(buf[:i+1]), buf[i+1:]...)
			c.checked = true
			return nil
		}
		if len(buf) >= maxRequestLine { // let net/http reject it
			c.pending, c.checked = buf, true
			return nil
		}
		if err != nil {
			return err
		}
	}
}

// fixRequestLine turns "SOURCE /m ICE/1.0" into HTTP/1.0 and escapes spaces
// and control bytes that some encoders put into the address.
func fixRequestLine(line []byte) []byte {
	s := strings.TrimRight(string(line), "\r\n")
	method, rest, ok := strings.Cut(s, " ")
	i := strings.LastIndexByte(rest, ' ')
	if !ok || i < 0 {
		return line
	}
	uri, proto := strings.Trim(rest[:i], " "), rest[i+1:]
	if strings.HasPrefix(proto, "ICE/") {
		proto = "HTTP/1.0"
	}
	if !strings.HasPrefix(proto, "HTTP/") {
		return line
	}
	if uri == "" || uri[0] != '/' && uri != "*" && !strings.Contains(uri, "://") {
		uri = "/" + uri
	}
	var b strings.Builder
	b.WriteString(method + " ")
	for i := range len(uri) {
		if c := uri[i]; c <= ' ' || c == 0x7F {
			const hex = "0123456789ABCDEF"
			b.WriteByte('%')
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		} else {
			b.WriteByte(c)
		}
	}
	return []byte(b.String() + " " + proto + "\r\n")
}

// addresses counts the open connections of every client address.
type addresses struct {
	mu sync.Mutex
	n  map[netip.Prefix]int
}

func (a *addresses) add(k netip.Prefix, d int) int {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.n == nil {
		a.n = map[netip.Prefix]int{}
	}
	n := a.n[k] + d
	if a.n[k] = n; n <= 0 {
		delete(a.n, k)
	}
	return n
}

// listener wraps accepted connections and enforces the connection limits.
type listener struct {
	net.Listener
	tls     *tls.Config // nil for plain ports
	max     int64
	open    *atomic.Int64
	refused *atomic.Int64
	perIP   int // not for this computer and exempt addresses
	ips     *addresses
	exempt  func(netip.Addr) bool
	proxies []netip.Prefix // these may send a PROXY protocol header
	rtmp    func(c net.Conn, first []byte, secure bool)
}

// admit counts a connection for its address, or refuses it.
func (l *listener) admit(a netip.Addr) (release func(), ok bool) {
	if !a.IsValid() || l.perIP <= 0 || a.IsLoopback() || l.exempt != nil && l.exempt(a) {
		return func() {}, true
	}
	k := auth.Key(a)
	if l.ips.add(k, 1) > l.perIP {
		l.ips.add(k, -1)
		l.refused.Add(1)
		return nil, false
	}
	return func() { l.ips.add(k, -1) }, true
}

func (l *listener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		if l.open.Add(1) > l.max {
			l.open.Add(-1)
			l.refused.Add(1)
			c.Close()
			continue
		}
		release := func() { l.open.Add(-1) }
		tcp, _ := c.(*net.TCPConn)
		ap, _ := netip.ParseAddrPort(c.RemoteAddr().String())
		peer := ap.Addr().Unmap()
		if slices.ContainsFunc(l.proxies, func(p netip.Prefix) bool { return p.Contains(peer) }) {
			c = &proxyConn{Conn: c, admit: l.admit}
		} else {
			done, ok := l.admit(peer)
			if !ok {
				release()
				c.Close()
				continue
			}
			release = func() { l.open.Add(-1); done() }
		}
		cc := &clientConn{Conn: c, tcp: tcp, release: sync.OnceFunc(release)}
		if l.tls != nil {
			cc.Conn, cc.rtmp = tls.Server(c, l.tls), l.rtmp // the handshake runs in the first Read, under the header timeout
		}
		return cc, nil
	}
}

// setTimes limits how long a request may take to arrive and its answer to
// leave. Taking over the connection lifts both limits.
func setTimes(w http.ResponseWriter, d time.Duration) {
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(d))
	rc.SetWriteDeadline(time.Now().Add(d))
}

// hijacked is a connection taken over from net/http.
type hijacked struct {
	net.Conn              // closes and accounts correctly
	raw      net.Conn     // write audio here
	tcp      *net.TCPConn // nil if raw is not plain TCP
}

func (e *Engine) hijack(w http.ResponseWriter) (*hijacked, *bufioReader, error) {
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		return nil, nil, err
	}
	h := &hijacked{Conn: conn, raw: conn}
	if cc, ok := conn.(*clientConn); ok {
		h.raw = cc.Conn
		if t, ok := cc.Conn.(*net.TCPConn); ok {
			h.tcp = t
		}
		if cc.tcp != nil {
			// Bounds kernel memory per slow listener.
			cc.tcp.SetWriteBuffer(e.cfg.SendBufferBytes)
		}
	}
	return h, rw.Reader, nil
}
