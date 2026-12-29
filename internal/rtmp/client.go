package rtmp

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync/atomic"
	"time"
)

// Client sends a stream to another server.
type Client struct {
	c      net.Conn
	r      *reader
	w      *writer
	stream uint32
	gone   chan error
	pong   atomic.Pointer[[]byte] // answer to a ping, sent with the next message
}

// Address is where a stream goes to: rtmp://host/app or rtmps://host/app, and the key.
type Address struct {
	TLS       bool
	Host      string // with port
	App, Key  string
	URL, name string
}

// ParseAddress checks an address. The key may be empty when it is part of the address.
func ParseAddress(s, key string) (*Address, error) {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil || u.Scheme != "rtmp" && u.Scheme != "rtmps" || u.Hostname() == "" || u.User != nil || len(s) > 1000 || len(key) > 1000 {
		return nil, errors.New("the address must look like rtmp://server/app or rtmps://server/app")
	}
	a := &Address{TLS: u.Scheme == "rtmps", Host: u.Host, name: u.Hostname(), Key: strings.TrimSpace(key)}
	if u.Port() == "" {
		port := "1935"
		if a.TLS {
			port = "443"
		}
		a.Host = net.JoinHostPort(u.Hostname(), port)
	}
	a.App = strings.Trim(u.EscapedPath(), "/")
	if a.Key == "" {
		i := strings.LastIndexByte(a.App, '/')
		if i < 0 {
			return nil, errors.New("the stream key is missing")
		}
		a.App, a.Key = a.App[:i], a.App[i+1:]
		if u.RawQuery != "" {
			a.Key += "?" + u.RawQuery
		}
	} else if u.RawQuery != "" {
		a.App += "?" + u.RawQuery
	}
	if a.App == "" || a.Key == "" {
		return nil, errors.New("the address needs an application name, for example rtmp://server/live")
	}
	a.URL = u.Scheme + "://" + u.Host + "/" + a.App
	return a, nil
}

// Dialer opens the connection, so that the caller can refuse internal addresses.
type Dialer func(ctx context.Context, network, address string) (net.Conn, error)

// Publish connects and starts a stream. ctx limits the time of that.
func Publish(ctx context.Context, dial Dialer, a *Address, tc *tls.Config) (*Client, error) {
	c, err := dial(ctx, "tcp", a.Host)
	if err != nil {
		return nil, err
	}
	ok := false
	defer func() {
		if !ok {
			c.Close()
		}
	}()
	if d, has := ctx.Deadline(); has {
		c.SetDeadline(d)
	}
	if a.TLS {
		cfg := &tls.Config{MinVersion: tls.VersionTLS12}
		if tc != nil {
			cfg = tc.Clone()
		}
		cfg.ServerName = a.name
		c = tls.Client(c, cfg)
	}
	p := &Client{c: c, r: newReader(c), w: newWriter(c), gone: make(chan error, 1)}
	if err := p.start(a); err != nil {
		return nil, err
	}
	c.SetDeadline(time.Time{})
	go p.drain()
	ok = true
	return p, nil
}

func (p *Client) start(a *Address) error {
	b := make([]byte, 1+handshakeSize)
	b[0] = 3
	rand.Read(b[9:])
	if _, err := p.c.Write(b); err != nil {
		return err
	}
	in := make([]byte, 1+2*handshakeSize)
	if err := p.r.full(in); err != nil {
		return err
	}
	if in[0] != 3 {
		return ErrProtocol
	}
	if _, err := p.c.Write(in[1 : 1+handshakeSize]); err != nil {
		return err
	}
	p.w.setSize(ourChunks)
	p.send(0, "connect", 1, []pair{{"app", a.App}, {"type", "nonprivate"}, {"flashVer", "FMLE/3.0 (compatible; rootStation)"}, {"tcUrl", a.URL}})
	if _, err := p.wait(1); err != nil {
		return err
	}
	p.send(0, "releaseStream", 2, nil, a.Key)
	p.send(0, "FCPublish", 3, nil, a.Key)
	p.send(0, "createStream", 4, nil)
	v, err := p.wait(4)
	if err != nil {
		return err
	}
	id := float64(0)
	if len(v) > 1 {
		id, _ = v[1].(float64)
	}
	if id < 1 || id > 1<<31 {
		return ErrProtocol
	}
	p.stream = uint32(id)
	p.send(p.stream, "publish", 5, nil, a.Key, "live")
	_, err = p.wait(0)
	return err
}

func (p *Client) send(stream uint32, values ...any) {
	p.w.message(3, &Message{Type: typeCommand, Stream: stream, Body: encodeAMF(values...)})
}

// wait reads until the answer to a command arrives; 0 waits for the status of the stream.
func (p *Client) wait(tx float64) ([]any, error) {
	if err := p.w.w.Flush(); err != nil {
		return nil, err
	}
	for range 200 {
		m, err := p.read()
		if err != nil {
			return nil, err
		}
		name, n, args, ok := command(m)
		if !ok {
			continue
		}
		var info Object
		if len(args) > 1 {
			info, _ = args[1].(Object)
		}
		text, _ := info["description"].(string)
		code, _ := info["code"].(string)
		switch {
		case name == "_error" && n == tx, name == "onStatus" && info["level"] == "error", name == "close":
			return nil, &Refusal{fmt.Sprintf("%.200s %.100s", text, code)}
		case name == "_result" && n == tx && tx != 0, name == "onStatus" && tx == 0 && code == "NetStream.Publish.Start":
			return args, nil
		}
	}
	return nil, ErrProtocol
}

// Refusal is the answer of a server that does not take the stream.
type Refusal struct{ Text string }

func (r *Refusal) Error() string { return "the other server refuses the stream: " + r.Text }

func (p *Client) read() (*Message, error) {
	for {
		m, err := p.r.next()
		if err != nil {
			return nil, err
		}
		p.ping(m)
		p.answer()
		if is, err := p.r.control(m); err != nil {
			return nil, err
		} else if !is {
			return m, nil
		}
	}
}

func (p *Client) ping(m *Message) {
	if m.Type == typeControl && len(m.Body) >= 6 && m.Body[0] == 0 && m.Body[1] == 6 {
		b := append([]byte{0, 7}, m.Body[2:6]...)
		p.pong.Store(&b)
	}
}

func (p *Client) answer() {
	if b := p.pong.Swap(nil); b != nil {
		p.w.message(2, &Message{Type: typeControl, Body: *b})
		p.w.w.Flush()
	}
}

// drain reads what the other server says while the stream runs.
func (p *Client) drain() {
	for {
		m, err := p.r.next()
		if err == nil {
			p.ping(m)
			if _, err = p.r.control(m); err == nil {
				name, _, args, _ := command(m)
				if name != "onStatus" || len(args) < 2 {
					continue
				}
				info, _ := args[1].(Object)
				if info["level"] != "error" {
					continue
				}
				text, _ := info["description"].(string)
				err = fmt.Errorf("the other server ended the stream: %.200s", text)
			}
		}
		if err == io.ErrUnexpectedEOF {
			err = errors.New("the other server closed the connection")
		}
		p.gone <- err
		p.c.Close()
		return
	}
}

// Send writes one audio, video or data message. It must finish within the time limit.
func (p *Client) Send(kind uint8, ms uint32, body []byte, limit time.Duration) error {
	id := uint8(4)
	if kind == TypeVideo {
		id = 6
	}
	p.c.SetWriteDeadline(time.Now().Add(limit))
	p.answer()
	p.w.message(id, &Message{Type: kind, Stream: p.stream, Time: ms, Body: body})
	if err := p.w.w.Flush(); err != nil {
		select {
		case why := <-p.gone:
			return why
		case <-time.After(100 * time.Millisecond):
		}
		return err
	}
	return nil
}

// Metadata describes the stream. Some platforms want it before the pictures.
func (p *Client) Metadata(width, height int, fps float64, limit time.Duration) error {
	o := []pair{{"width", float64(width)}, {"height", float64(height)}, {"videocodecid", float64(7)}, {"audiocodecid", float64(10)}, {"encoder", "rootStation"}}
	if fps > 0 {
		o = append(o, pair{"framerate", fps})
	}
	return p.Send(TypeData, 0, encodeAMF("@setDataFrame", "onMetaData", o), limit)
}

// Close ends the stream properly. A connection that is closed at once throws away
// what the other server has not read yet, so that server gets a moment to finish.
func (p *Client) Close() {
	defer p.c.Close()
	p.c.SetWriteDeadline(time.Now().Add(time.Second))
	p.send(0, "FCUnpublish", 6, nil)
	p.send(0, "deleteStream", 7, nil, int(p.stream))
	if p.w.w.Flush() != nil {
		return
	}
	if c, ok := p.c.(interface{ CloseWrite() error }); !ok || c.CloseWrite() != nil {
		return
	}
	select {
	case <-p.gone:
	case <-time.After(2 * time.Second):
	}
}
