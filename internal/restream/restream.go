// Package restream sends video streams on to other platforms by RTMP. The
// server runs in a container of its own that reaches the internet but nothing
// else of this system; the video service, which has no network, talks to it
// over a unix socket.
//
// The client sends one JSON line and then the stream as FLV. The server
// answers with JSON lines: one when the platform has accepted the stream, one
// at the end if there was a problem.
package restream

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"net/url"
	"os"
	"strings"
	"time"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/rtmp"
)

// Socket is the name of the socket in the folder that both services share.
const Socket = "forward.sock"

const (
	greeting    = 5 * time.Second
	connectTime = 15 * time.Second
	sendTime    = 15 * time.Second // a platform that takes nothing for so long is gone
	silence     = 60 * time.Second
	maxTag      = 16 << 20
)

// Request is the first line of the client.
type Request struct {
	Name   string  `json:"name"` // for the log
	URL    string  `json:"url"`
	Key    string  `json:"key"`
	Width  int     `json:"width"`
	Height int     `json:"height"`
	FPS    float64 `json:"fps"`
}

// Reply is a line of the server.
type Reply struct {
	Code  string `json:"code"` // connected, or a reason: address, refused, unreachable, lost
	Error string `json:"error,omitempty"`
}

var errPrivate = errors.New("this address belongs to a private network")

// Server connects to platforms.
type Server struct {
	Private bool // also to addresses in private networks
	Max     int
	slots   chan struct{}
}

func (s *Server) ListenAndServe(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		return err
	}
	s.slots = make(chan struct{}, max(s.Max, 1))
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		select {
		case s.slots <- struct{}{}:
			go func() {
				defer func() { <-s.slots }()
				s.handle(c)
			}()
		default:
			c.Close()
		}
	}
}

// special are networks that IsPrivate and its sisters do not know.
var special = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"), netip.MustParsePrefix("100.64.0.0/10"), netip.MustParsePrefix("192.0.0.0/24"), netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("240.0.0.0/4"), netip.MustParsePrefix("64:ff9b::/96"), netip.MustParsePrefix("64:ff9b:1::/48"), netip.MustParsePrefix("2002::/16"),
}

// Public reports whether an address is one of the internet. Owners of
// stations choose the targets, and they must not reach what is behind us.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if !a.IsGlobalUnicast() || a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast() {
		return false
	}
	for _, p := range special {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

// dial looks the name up itself, so that the address that was checked is the
// one that is used.
func (s *Server) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, err
	}
	list, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	err = errPrivate
	for _, a := range list {
		if !s.Private && !Public(a) {
			continue
		}
		var c net.Conn
		if c, err = (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, network, net.JoinHostPort(a.Unmap().String(), port)); err == nil {
			return c, nil
		}
	}
	return nil, err
}

// withoutKey takes the stream key out of a text: some platforms repeat it.
func withoutKey(text, key string) string {
	short, _, _ := strings.Cut(key, "?") // many keys have parameters that only some repeat
	for _, k := range []string{key, url.QueryEscape(key), url.PathEscape(key), short} {
		if k != "" {
			text = strings.ReplaceAll(text, k, "***")
		}
	}
	return text
}

func (s *Server) handle(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(greeting))
	rd := bufio.NewReaderSize(c, 64<<10)
	line, err := rd.ReadSlice('\n')
	var q Request
	if err != nil || json.Unmarshal(line, &q) != nil {
		return
	}
	c.SetDeadline(time.Time{})
	say := func(code string, err error) {
		r := Reply{Code: code}
		if err != nil {
			r.Error = withoutKey(err.Error(), q.Key)
			slog.Warn("sending on", "stream", q.Name, "code", code, "err", r.Error)
		} else {
			slog.Info("sending on", "stream", q.Name, "code", code)
		}
		c.SetWriteDeadline(time.Now().Add(greeting))
		json.NewEncoder(c).Encode(r)
	}
	a, err := rtmp.ParseAddress(q.URL, q.Key)
	if err != nil {
		say("address", err)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), connectTime)
	defer cancel()
	p, err := rtmp.Publish(ctx, s.dial, a, nil)
	if err != nil {
		code := "unreachable"
		if errors.Is(err, errPrivate) {
			code = "address"
		} else if r := (*rtmp.Refusal)(nil); errors.As(err, &r) {
			code = "refused"
		}
		say(code, err)
		return
	}
	defer p.Close()
	say("connected", nil)
	if err := send(p, c, rd, &q); err != nil {
		say("lost", err)
	}
}

func send(p *rtmp.Client, c net.Conn, rd io.Reader, q *Request) error {
	if err := p.Metadata(q.Width, q.Height, q.FPS, sendTime); err != nil {
		return err
	}
	c.SetReadDeadline(time.Now().Add(silence))
	if err := av.ReadFLVHead(rd); err != nil {
		return nil // the stream was over at once
	}
	for {
		c.SetReadDeadline(time.Now().Add(silence))
		kind, ms, body, err := av.ReadTag(rd, maxTag)
		if err != nil {
			return nil // the stream is over
		}
		if kind != rtmp.TypeAudio && kind != rtmp.TypeVideo {
			return fmt.Errorf("unexpected tag %d", kind)
		}
		if err := p.Send(kind, ms, body, sendTime); err != nil {
			return err
		}
	}
}

// Conn is a stream on its way to one platform.
type Conn struct {
	net.Conn
	rd *bufio.Reader
}

// Dial asks the server to connect. Replies tell how it went.
func Dial(path string, q Request) (*Conn, error) {
	c, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return nil, err
	}
	c.SetWriteDeadline(time.Now().Add(greeting))
	if err := json.NewEncoder(c).Encode(q); err != nil {
		c.Close()
		return nil, err
	}
	c.SetWriteDeadline(time.Time{})
	return &Conn{c, bufio.NewReaderSize(c, 4096)}, nil
}

// Next waits for the next line of the server.
func (c *Conn) Next() (r Reply, err error) {
	line, err := c.rd.ReadSlice('\n')
	if err == nil {
		err = json.Unmarshal(line, &r)
	}
	return
}
