package video

import (
	"bufio"
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/rtmp"
	"rootstation.com/broadcast-server/internal/transcode"
)

// What an attacker could do. No FFmpeg is needed: the pictures are not real.

func publish(r *rig, key string) (*rtmp.Client, error) {
	a, err := rtmp.ParseAddress("rtmp://"+r.e.VideoAddr()+"/live", key)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return rtmp.Publish(ctx, (&net.Dialer{}).DialContext, a, nil)
}

// broadcast connects an encoder that has sent the format of its pictures.
func broadcast(r *rig) *rtmp.Client {
	r.t.Helper()
	p, err := publish(r, "tv1_"+testKey)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { p.Close() })
	sps, _ := base64.StdEncoding.DecodeString("Z2QAH6zZQFAFuwFqAgICgAAAAwCAAAAeB4wYyw==")
	v, err := av.ParseVideo(sps, []byte{0x68, 0xEB, 0xE3, 0xCB, 0x22, 0xC0})
	if err != nil {
		r.t.Fatal(err)
	}
	p.Send(rtmp.TypeVideo, 0, av.VideoHeader(v), time.Second)
	return p
}

func keyFrame(size int) []byte {
	b := []byte{0x17, 1, 0, 0, 0, 0, byte(size >> 16), byte(size >> 8), byte(size), 0x65}
	return append(b, make([]byte, size-1)...)
}

// onAir sends some seconds at once and returns the media playlist.
func onAir(r *rig, base string) (p *rtmp.Client, media string) {
	r.t.Helper()
	p = broadcast(r)
	for i := range 20 {
		if i == 19 {
			time.Sleep(soundWait + 100*time.Millisecond) // until then the service waits for sound
		}
		if err := p.Send(rtmp.TypeVideo, uint32(i*1000), keyFrame(150_000), 5*time.Second); err != nil {
			r.t.Fatal(err)
		}
	}
	r.wait("the stream", func() bool {
		a, err := http.Get(base + "/tv1/live.m3u8")
		if err != nil {
			return false
		}
		defer a.Body.Close()
		b, _ := io.ReadAll(a.Body)
		media = variantRE.FindString(string(b))
		return a.StatusCode == 200 && media != ""
	})
	return p, media
}

func TestSilentConnections(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(nil), nil)
	for range maxEncoders + 50 {
		c, err := net.Dial("tcp", r.e.VideoAddr())
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
	}
	time.Sleep(300 * time.Millisecond)
	if _, err := publish(r, "tv1_"+testKey); err == nil {
		t.Error("one address may hold more than its share")
	}
	// From elsewhere it still works.
	var l lobby
	open := func() net.Conn { a, b := net.Pipe(); t.Cleanup(func() { a.Close(); b.Close() }); return a }
	var list []*guest
	for i := range maxEncoders {
		g := l.enter(open())
		if ok := l.is(g, netip.MustParseAddr("203.0.113.7")); ok != (i < maxFromOne) {
			t.Fatal(i, ok)
		}
		list = append(list, g)
	}
	g := l.enter(open())
	if !l.is(g, netip.MustParseAddr("203.0.113.8")) {
		t.Error("another address is refused")
	}
	if l.is(list[0], netip.MustParseAddr("203.0.113.9")) || len(l.list) != maxEncoders {
		t.Error("the oldest one did not have to go")
	}
	for _, g := range append(list, g, g) {
		l.leave(g)
	}
	if len(l.list)+len(l.from) != 0 {
		t.Error("something is left", len(l.list), l.from)
	}
}

func TestJumpingClock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	ln, err := net.Listen("unix", filepath.Join(dir, transcode.Socket))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	var jobs atomic.Int64
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				jobs.Add(1)
				io.Copy(io.Discard, bufio.NewReader(c))
				time.Sleep(300 * time.Millisecond) // FFmpeg starts and ends
			}()
		}
	}()
	r := start(t, snapshot(func(s *config.Snapshot) { s.Stations[0].Video.Qualities = []int{480, 360} }), func(c *Config) { c.TranscodeDir = dir })
	for range 6 { // it connects again and again
		p := broadcast(r)
		for i := 0; i < 1000 && err == nil; i++ {
			for range 2 {
				err = p.Send(rtmp.TypeVideo, uint32(i%2)*20_000, keyFrame(10), time.Second)
			}
			time.Sleep(time.Millisecond)
		}
		if err == nil {
			t.Fatal("the encoder may go on")
		}
		err = nil
		r.wait("the reason", func() bool { x := r.status().Problem; return x != nil && x.Code == "jumps" })
	}
	if n := jobs.Load(); n > 10 {
		t.Error(n, "jobs were started")
	}
}

func TestGreedyViewer(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(nil), nil)
	_, media := onAir(r, r.base)
	_, text := r.get(media)
	u := r.base + strings.TrimSuffix(media, "media.m3u8") + regexp.MustCompile(`(?m)^\d+\.m4s$`).FindString(text)
	var wg sync.WaitGroup
	var total, refused atomic.Int64
	const seconds = 4
	for range 16 {
		wg.Go(func() {
			for end := time.Now().Add(seconds * time.Second); time.Now().Before(end); {
				a, err := http.Get(u)
				if err != nil {
					continue
				}
				n, _ := io.Copy(io.Discard, a.Body)
				a.Body.Close()
				total.Add(n)
				if a.StatusCode == 429 {
					refused.Add(1)
					time.Sleep(5 * time.Millisecond)
				}
			}
		})
	}
	wg.Wait()
	// A minute of 6,000 kbps at once, twice of that per second, and what was running.
	if most := int64(6000*125*(60+2*(seconds+1)) + 16*200_000); total.Load() > most || refused.Load() == 0 {
		t.Errorf("one session got %d MB of at most %d, %d times refused", total.Load()>>20, most>>20, refused.Load())
	}
	if code, _ := r.get(r.open("/tv1/live.m3u8")); code != 200 {
		t.Error("another viewer gets", code)
	}
	r.wait("the end of all requests", func() bool {
		r.s.viewers.mu.Lock()
		defer r.s.viewers.mu.Unlock()
		for _, v := range r.s.viewers.byKey {
			if v.open != 0 {
				return false
			}
		}
		return true
	})
}

// One viewer of an edge server asks for pieces that do not exist and does not
// wait for the answers.
func TestImpatientViewer(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(nil), nil)
	_, edge := withEdge(t, r, nil)
	_, media := onAir(r, edge)
	_, text := r.get(r.open("/tv1/live.m3u8"))
	all := regexp.MustCompile(`(?m)^(\d+)\.m4s$`).FindAllStringSubmatch(text, -1)
	last, _ := strconv.Atoi(all[len(all)-1][1])
	before := runtime.NumGoroutine()
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range 100 {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
				q, _ := http.NewRequestWithContext(ctx, "GET", fmt.Sprintf("%s%s%d.%d.m4s", edge, strings.TrimSuffix(media, "media.m3u8"), last+1+i%3, i*8+w), nil)
				if a, err := http.DefaultClient.Do(q); err == nil {
					a.Body.Close()
				}
				cancel()
			}
		})
	}
	time.Sleep(time.Second)
	begin := time.Now()
	c := http.Client{Timeout: 10 * time.Second}
	a, err := c.Get(edge + "/tv1/live.m3u8")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(a.Body)
	a.Body.Close()
	if a, err = c.Get(edge + variantRE.FindString(string(b))); err != nil || a.StatusCode != 200 {
		t.Fatal(a, err)
	}
	a.Body.Close()
	if d := time.Since(begin); d > time.Second {
		t.Error("a new viewer waits", d)
	}
	wg.Wait()
	time.Sleep(200 * time.Millisecond)
	if n := runtime.NumGoroutine() - before; n > 300 {
		t.Error(n, "requests are still running")
	}
}

func TestInventedStations(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(nil), nil)
	for i := range 5 {
		if _, code, _ := r.s.checkEncoder(netip.MustParseAddr("203.0.113.7"), strings.Repeat("a", 60_000)+strconv.Itoa(i), nil); code != "wrong_key" {
			t.Fatal(code)
		}
	}
	for app, want := range map[string]string{"live": "live", "live/tv1_" + testKey: "live", "tv1_" + testKey: "tv1", "live?key=" + testKey: "live", "": ""} {
		if x := appName(app); x != want {
			t.Errorf("%q: %q", app, x)
		}
	}
}
