package rtmp

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestAMF(t *testing.T) {
	b := encodeAMF("connect", 1, []pair{{"app", "live"}, {"n", 2.5}, {"yes", true}, {"no", nil}})
	v, err := decodeAMF(b)
	if err != nil || len(v) != 3 || v[0] != "connect" || v[1] != 1.0 {
		t.Fatal(v, err)
	}
	if o := v[2].(Object); o["app"] != "live" || o["n"] != 2.5 || o["yes"] != true || o["no"] != nil {
		t.Error(o)
	}
	for i := range b { // cut or changed input must not crash
		decodeAMF(b[:i])
		for x := range 256 {
			c := bytes.Clone(b)
			c[i] = byte(x)
			decodeAMF(c)
		}
	}
	if _, err := decodeAMF(bytes.Repeat([]byte{3, 0, 1, 'a'}, 10000)); err == nil {
		t.Error("endless nesting accepted")
	}
	if _, err := decodeAMF([]byte{10, 0xFF, 0xFF, 0xFF, 0xFF, 5}); err == nil {
		t.Error("impossible array accepted")
	}
}

func TestChunks(t *testing.T) {
	var buf bytes.Buffer
	w := newWriter(&buf)
	big := bytes.Repeat([]byte("0123456789"), 1000)
	list := []*Message{{Type: TypeVideo, Stream: 1, Time: 5, Body: big}, {Type: TypeAudio, Stream: 1, Time: 0xFFFFFF, Body: big[:300]}, {Type: TypeVideo, Stream: 1, Time: 0xFFFFFFF0, Body: big[:128]}, {Type: TypeVideo, Stream: 1, Time: 7, Body: []byte{}}}
	for i, m := range list {
		if i == 2 {
			w.setSize(1000)
		}
		w.message(6, m)
	}
	w.w.Flush()
	raw := bytes.Clone(buf.Bytes())
	r := newReader(&buf)
	r.limit = maxMedia
	for _, want := range list {
		m, err := r.next()
		if err == nil && m.Type == typeChunkSize {
			r.control(m)
			m, err = r.next()
		}
		if err != nil || m.Type != want.Type || m.Time != want.Time || !bytes.Equal(m.Body, want.Body) {
			t.Fatal(m, err)
		}
	}
	// A sender that uses the short headers.
	short := []byte{0x04, 0, 0, 10, 0, 0, 2, 8, 1, 0, 0, 0, 'a', 'b', // type 0
		0x44, 0, 0, 20, 0, 0, 2, 8, 'c', 'd', // type 1, 20 later
		0x84, 0, 0, 5, 'e', 'f', // type 2, 5 later
		0xC4, 'g', 'h'} // type 3, again 5 later
	r = newReader(bytes.NewReader(short))
	for _, at := range []uint32{10, 30, 35, 40} {
		if m, err := r.next(); err != nil || m.Time != at || len(m.Body) != 2 {
			t.Fatal(m, err)
		}
	}
	// Too large, too many, damaged.
	r = newReader(bytes.NewReader([]byte{4, 0, 0, 0, 0xFF, 0xFF, 0xFF, 9, 1, 0, 0, 0}))
	if _, err := r.next(); !errors.Is(err, ErrProtocol) {
		t.Error(err)
	}
	var many []byte
	for id := range byte(20) {
		many = append(many, id+3, 0, 0, 0, 0, 0, 200, 9, 1, 0, 0, 0)
		many = append(many, make([]byte, 128)...)
	}
	r = newReader(bytes.NewReader(many))
	if _, err := r.next(); !errors.Is(err, ErrProtocol) || len(r.streams) != maxStreams {
		t.Error(err, len(r.streams))
	}
	for range 3000 {
		c := bytes.Clone(raw)
		for range 3 {
			c[rand.IntN(min(len(c), 400))] = byte(rand.Uint32())
		}
		r := newReader(bytes.NewReader(c))
		for {
			m, err := r.next()
			if err != nil {
				break
			}
			if _, err := r.control(m); err != nil {
				break
			}
		}
	}
}

// serve accepts one publisher and collects its messages.
func serve(t *testing.T, check func(*Publisher) string) (addr string, got func() (*Publisher, []*Message, error)) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	var p *Publisher
	var list []*Message
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer ln.Close()
		var c net.Conn
		if c, err = ln.Accept(); err != nil {
			return
		}
		defer c.Close()
		c.(*net.TCPConn).SetReadBuffer(32 << 10)
		c.SetDeadline(time.Now().Add(30 * time.Second))
		if p, err = Accept(c); err != nil {
			return
		}
		if why := check(p); why != "" {
			p.Refuse(why)
			err = errors.New(why)
			return
		}
		p.Allow()
		time.Sleep(200 * time.Millisecond) // a slow server still has much to read when the client is done
		for {
			m, rerr := p.Read()
			if rerr != nil {
				if rerr != io.EOF {
					err = rerr
				}
				return
			}
			list = append(list, m)
		}
	}()
	return ln.Addr().String(), func() (*Publisher, []*Message, error) { <-done; return p, list, err }
}

func allow(*Publisher) string { return "" }

func TestFFmpegPublishes(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	addr, got := serve(t, allow)
	out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=1280x720:rate=30", "-f", "lavfi", "-i", "sine", "-t", "5",
		"-c:v", "libx264", "-preset", "ultrafast", "-b:v", "6M", "-c:a", "aac", "-f", "flv", "rtmp://"+addr+"/live/tv1_secret?x=1").CombinedOutput()
	if err != nil {
		t.Fatal(err, string(out))
	}
	p, list, err := got()
	if err != nil {
		t.Fatal(err)
	}
	video, audio := 0, 0
	for _, m := range list {
		if m.Type == TypeVideo {
			video++
		} else {
			audio++
		}
	}
	if p.App != "live" || p.Name != "tv1_secret?x=1" || !strings.HasPrefix(p.Encoder, "Lavf") || video < 151 || audio < 200 || p.Received() < 1e5 {
		t.Error(p.App, p.Name, p.Encoder, video, audio, p.Received())
	}
	addr, got = serve(t, func(*Publisher) string { return "The stream key is wrong." })
	out, err = exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2", "-t", "5", "-c:v", "libx264", "-f", "flv", "rtmp://"+addr+"/live/x").CombinedOutput()
	got()
	if err == nil || !strings.Contains(string(out), "The stream key is wrong.") {
		t.Error("the encoder does not learn why:", err, string(out))
	}
}

func TestClient(t *testing.T) {
	addr, got := serve(t, allow)
	a, err := ParseAddress("rtmp://"+addr+"/live2", "key?a=b")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c, err := Publish(ctx, (&net.Dialer{}).DialContext, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 100 {
		if err := c.Send(TypeVideo, uint32(i*33), bytes.Repeat([]byte{byte(i)}, 20000), time.Second); err != nil {
			t.Fatal(err)
		}
	}
	c.Close()
	p, list, err := got()
	if err != nil || p.App != "live2" || p.Name != "key?a=b" || len(list) != 100 || list[99].Time != 99*33 || len(list[99].Body) != 20000 {
		t.Fatal(p, len(list), err)
	}
	addr, got = serve(t, func(*Publisher) string { return "go away" })
	a, _ = ParseAddress("rtmp://"+addr+"/live/k", "")
	if _, err := Publish(ctx, (&net.Dialer{}).DialContext, a, nil); err == nil || !strings.Contains(err.Error(), "go away") {
		t.Error(err)
	}
	got()
}

func TestAddress(t *testing.T) {
	for _, c := range []struct{ url, key, host, app, name string }{
		{"rtmp://a.rtmp.youtube.com/live2", "abcd", "a.rtmp.youtube.com:1935", "live2", "abcd"},
		{"rtmps://live-api-s.facebook.com:443/rtmp/", "FB-1?s=2", "live-api-s.facebook.com:443", "rtmp", "FB-1?s=2"},
		{"rtmps://example.com/app/inst/key?x=y", "", "example.com:443", "app/inst", "key?x=y"},
	} {
		a, err := ParseAddress(c.url, c.key)
		if err != nil || a.Host != c.host || a.App != c.app || a.Key != c.name {
			t.Errorf("%+v %v", a, err)
		}
	}
	for _, bad := range []string{"", "http://example.com/a/b", "rtmp:///a/b", "rtmp://example.com", "rtmp://example.com/a", "rtmp://u:p@example.com/a/b"} {
		if _, err := ParseAddress(bad, ""); err == nil {
			t.Error("accepted", bad)
		}
	}
}

func TestStrangers(t *testing.T) {
	for _, in := range [][]byte{[]byte("GET / HTTP/1.1\r\n\r\n"), {}, append([]byte{3}, make([]byte, 5000)...), append(append([]byte{3}, make([]byte, 3072)...), bytes.Repeat([]byte{0xC5}, 100)...)} {
		a, b := net.Pipe()
		go func() {
			go io.Copy(io.Discard, a)
			a.Write(in)
			a.Close()
		}()
		b.SetDeadline(time.Now().Add(5 * time.Second))
		if _, err := Accept(b); err == nil {
			t.Error("accepted")
		}
		b.Close()
	}
}
