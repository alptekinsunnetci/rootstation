package engine

import (
	"bufio"
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/events"
)

const testPassword = "cok-gizli-123"

var testHash = sync.OnceValue(func() string { h, _ := auth.HashPassword(testPassword); return h })

func baseSnapshot() *config.Snapshot {
	return &config.Snapshot{Stations: []config.Station{
		{ID: "radyo1", Name: "Radyo Bir", SourcePasswordHash: testHash(), Mounts: []config.Mount{
			{Name: "canli", Aliases: []string{"radyo1"}, Hold: 0.3, GiveUp: 1},
			{Name: "yedek", Hold: 0.3, GiveUp: 1},
		}},
		{ID: "radyo2", SourcePasswordHash: func() string { h, _ := auth.HashPassword("baska"); return h }(),
			Mounts: []config.Mount{{Name: "canli"}}},
	}}
}

func startEngine(t *testing.T, s *config.Snapshot, tweak func(*config.Engine)) *Engine {
	t.Helper()
	cfg := &config.Engine{Listen: []string{"127.0.0.1:0"}, Internal: "127.0.0.1:0", DataDir: t.TempDir(), Hostname: "yayin.test"}
	if err := cfg.SetDefaults("."); err != nil {
		t.Fatal(err)
	}
	if tweak != nil {
		tweak(cfg)
		if err := cfg.SetDefaults("."); err != nil {
			t.Fatal(err)
		}
	}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.Close)
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := e.Apply(s); err != nil {
		t.Fatal(err)
	}
	if err := e.Start(); err != nil {
		t.Fatal(err)
	}
	return e
}

func dial(t *testing.T, e *Engine) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", e.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func basic(pw string) string {
	return "Authorization: Basic " + base64.StdEncoding.EncodeToString([]byte("source:"+pw)) + "\r\n"
}

// connectSource sends a raw request head and returns the first reply line.
func connectSource(t *testing.T, e *Engine, head string) (net.Conn, string) {
	t.Helper()
	c := dial(t, e)
	io.WriteString(c, head+"\r\n")
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		t.Fatalf("no reply: %v", err)
	}
	return c, strings.TrimSpace(line)
}

// broadcaster feeds synthetic audio in real time until stopped.
type broadcaster struct {
	conn net.Conn
	quit chan struct{}
	wg   sync.WaitGroup
	sent atomic.Uint32
}

func (b *broadcaster) stop() {
	select {
	case <-b.quit:
	default:
		close(b.quit)
	}
	b.wg.Wait()
	b.conn.Close()
}

func broadcast(t *testing.T, e *Engine, path string, codec audio.Codec, tag uint16) *broadcaster {
	t.Helper()
	c, line := connectSource(t, e, "SOURCE "+path+" ICE/1.0\r\n"+basic(testPassword)+"Content-Type: "+codec.ContentType()+"\r\n")
	if !strings.Contains(line, "200") {
		t.Fatalf("source refused: %s", line)
	}
	b := &broadcaster{conn: c, quit: make(chan struct{})}
	b.wg.Go(func() {
		tick := time.NewTicker(26 * time.Millisecond)
		defer tick.Stop()
		for n := uint32(0); ; n++ {
			if n >= 60 { // a first burst so that listeners can connect at once
				select {
				case <-tick.C:
				case <-b.quit:
					return
				}
			}
			if _, err := c.Write(audio.SynthFrame(codec, 128, tag, n)); err != nil {
				return
			}
			b.sent.Store(n + 1)
		}
	})
	t.Cleanup(b.stop)
	waitFor(t, "stream on air", func() bool { p := e.lookup(path).Program(); return p != nil && p.Ring.Head() > 0 })
	return b
}

func waitFor(t *testing.T, what string, f func() bool) {
	t.Helper()
	for end := time.Now().Add(8 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if f() {
			return
		}
	}
	t.Fatalf("timeout waiting for: %s", what)
}

// player reads a stream and checks every frame.
type player struct {
	resp   *http.Response
	mu     sync.Mutex
	order  []uint16 // source tags in the order heard
	last   map[uint16]uint32
	gaps   int
	junk   int64
	titles []string
	err    error
	done   chan struct{}
}

func listen(t *testing.T, e *Engine, path string, codec audio.Codec, icy bool) *player {
	t.Helper()
	p, err := tryListen(t, e, path, codec, icy)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func tryListen(t *testing.T, e *Engine, path string, codec audio.Codec, icy bool) (*player, error) {
	t.Helper()
	req, _ := http.NewRequest("GET", "http://"+e.Addr()+path, nil)
	if icy {
		req.Header.Set("Icy-MetaData", "1")
	}
	resp, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		return nil, fmt.Errorf("listener got %s", resp.Status)
	}
	p := &player{resp: resp, last: map[uint16]uint32{}, done: make(chan struct{})}
	t.Cleanup(func() { resp.Body.Close(); <-p.done })
	parser := audio.NewParser(codec)
	metaint, _ := strconv.Atoi(resp.Header.Get("icy-metaint"))
	if icy != (metaint > 0) {
		t.Fatalf("icy-metaint %d", metaint)
	}
	go func() {
		defer close(p.done)
		r := bufio.NewReader(resp.Body)
		buf := make([]byte, 16000)
		for {
			var n int
			var err error
			if metaint > 0 {
				n, err = io.ReadFull(r, buf[:metaint])
			} else {
				n, err = r.Read(buf)
			}
			p.mu.Lock()
			parser.Write(buf[:n], p.frame(codec))
			p.junk = parser.Discarded()
			p.mu.Unlock()
			if err == nil && metaint > 0 {
				var l byte
				if l, err = r.ReadByte(); err == nil && l > 0 {
					b := make([]byte, int(l)*16)
					if _, err = io.ReadFull(r, b); err == nil {
						p.mu.Lock()
						p.titles = append(p.titles, strings.TrimRight(string(b), "\x00"))
						p.mu.Unlock()
					}
				}
			}
			if err != nil {
				p.mu.Lock()
				p.err = err
				p.mu.Unlock()
				return
			}
		}
	}()
	return p, nil
}

func (p *player) frame(codec audio.Codec) func(audio.Frame) {
	return func(f audio.Frame) {
		tag, n, ok := audio.SynthInfo(codec, f.Data)
		if !ok {
			p.junk++
			return
		}
		if prev, seen := p.last[tag]; seen && n != prev+1 && n != 0 {
			p.gaps++
		}
		p.last[tag] = n
		if len(p.order) == 0 || p.order[len(p.order)-1] != tag {
			p.order = append(p.order, tag)
		}
	}
}

func (p *player) heard(tag uint16) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.order) > 0 && p.order[len(p.order)-1] == tag
}

func (p *player) check(t *testing.T) {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.gaps != 0 || p.junk != 0 || p.err != nil {
		t.Fatalf("gaps=%d junk=%d err=%v", p.gaps, p.junk, p.err)
	}
}

func TestSourceProtocols(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	a := basic(testPassword)
	for _, c := range []struct{ name, head, want string }{
		{"legacy", "SOURCE /radyo1/canli ICE/1.0\r\n" + a + "Content-Type: audio/mpeg\r\n", "HTTP/1.0 200"},
		{"legacy without slash", "SOURCE radyo1/canli HTTP/1.0\r\n" + a, "HTTP/1.0 200"},
		{"put raw", "PUT /radyo1/canli HTTP/1.1\r\nHost: x\r\n" + a + "Content-Type: audio/aac\r\n", "HTTP/1.1 200"},
		{"put expect", "PUT /radyo1/canli HTTP/1.1\r\nHost: x\r\nExpect: 100-continue\r\n" + a + "Content-Type: audio/mpeg\r\n", "HTTP/1.1 100"},
		{"alias", "SOURCE /radyo1 ICE/1.0\r\n" + a, "HTTP/1.0 200"},
		{"auto alias", "SOURCE /radyo1_canli ICE/1.0\r\n" + a, "HTTP/1.0 200"},
		{"ogg", "SOURCE /radyo1/canli ICE/1.0\r\n" + a + "Content-Type: application/ogg\r\n", "HTTP/1.0 200"},
		{"opus", "PUT /radyo1/canli HTTP/1.1\r\nHost: x\r\n" + a + "Content-Type: audio/ogg; codecs=opus\r\n", "HTTP/1.1 200"},
		{"flac", "SOURCE /radyo1/canli ICE/1.0\r\n" + a + "Content-Type: audio/flac\r\n", "HTTP/1.0 200"},
		{"webm", "SOURCE /radyo1/canli ICE/1.0\r\n" + a + "Content-Type: audio/webm\r\n", "415"},
		{"no password", "SOURCE /radyo1/canli ICE/1.0\r\n", "401"},
		{"wrong password", "SOURCE /radyo1/canli ICE/1.0\r\n" + basic("nope"), "401"},
		{"password of another station", "SOURCE /radyo2/canli ICE/1.0\r\n" + a, "401"},
		{"unknown mount", "SOURCE /radyo1/yok ICE/1.0\r\n" + a, "404"},
	} {
		conn, line := connectSource(t, e, c.head)
		if !strings.Contains(line, c.want) {
			t.Errorf("%s: %q, want %s", c.name, line, c.want)
		}
		if strings.Contains(c.want, "HTTP") {
			waitFor(t, "source attached", func() bool { return e.lookup("/radyo1").Source() != nil })
			_, busy := connectSource(t, e, "SOURCE /radyo1/canli ICE/1.0\r\n"+a)
			if !strings.Contains(busy, "403") {
				t.Errorf("%s: second source got %q", c.name, busy)
			}
		}
		conn.Close()
		waitFor(t, "source gone", func() bool { return e.lookup("/radyo1").Source() == nil })
	}
}

func TestChunkedSource(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	c, line := connectSource(t, e, "PUT /radyo1/canli HTTP/1.1\r\nHost: x\r\nTransfer-Encoding: chunked\r\n"+basic(testPassword)+"Content-Type: audio/aac\r\n")
	if !strings.Contains(line, "200") {
		t.Fatal(line)
	}
	var data []byte
	for i := range uint32(200) {
		data = append(data, audio.SynthFrame(audio.AAC, 64, 5, i)...)
	}
	for len(data) > 0 {
		n := min(333, len(data))
		fmt.Fprintf(c, "%x\r\n%s\r\n", n, data[:n])
		data = data[n:]
	}
	waitFor(t, "on air", func() bool { p := e.lookup("/radyo1").Program(); return p != nil && p.Ring.Head() > 5 })
	p := listen(t, e, "/radyo1/canli", audio.AAC, false)
	waitFor(t, "frames", func() bool { return p.heard(5) })
	p.check(t)
}

func TestFailedLoginsAreLimited(t *testing.T) {
	t.Parallel()
	s := baseSnapshot()
	s.Limits.AuthFailures = 3
	e := startEngine(t, s, nil)
	for range 3 {
		connectSource(t, e, "SOURCE /radyo1/canli ICE/1.0\r\n"+basic("nope"))
	}
	if _, line := connectSource(t, e, "SOURCE /radyo1/canli ICE/1.0\r\n"+basic(testPassword)); !strings.Contains(line, "429") {
		t.Fatal(line)
	}
}

func TestListenersGetEveryFrame(t *testing.T) {
	t.Parallel()
	for _, codec := range []audio.Codec{audio.MP3, audio.AAC} {
		t.Run(codec.String(), func(t *testing.T) {
			t.Parallel()
			e := startEngine(t, baseSnapshot(), nil)
			b := broadcast(t, e, "/radyo1/canli", codec, 1)
			var ps []*player
			for i := range 20 {
				ps = append(ps, listen(t, e, "/radyo1/canli", codec, i%2 == 0))
			}
			target := b.sent.Load() + 80
			for _, p := range ps {
				waitFor(t, "frames", func() bool { p.mu.Lock(); defer p.mu.Unlock(); return p.last[1] >= target })
				p.check(t)
			}
		})
	}
}

func metadata(t *testing.T, e *Engine, query string) int {
	t.Helper()
	c := dial(t, e)
	io.WriteString(c, "GET /admin/metadata?"+query+" HTTP/1.0\r\n"+basic(testPassword)+"\r\n")
	r, err := http.ReadResponse(bufio.NewReader(c), nil)
	if err != nil {
		t.Fatal(err)
	}
	r.Body.Close()
	return r.StatusCode
}

func TestTurkishMetadata(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	if metadata(t, e, "mount=/radyo1/canli&mode=updinfo&song=x") != 400 {
		t.Fatal("metadata without source accepted")
	}
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	p := listen(t, e, "/radyo1/canli", audio.MP3, true)
	for query, want := range map[string]string{
		"mount=/radyo1/canli&mode=updinfo&song=%C5%9Eebnem+Ferah+-+Sil+Ba%C5%9Ftan":                "Şebnem Ferah - Sil Baştan",
		"mount=/radyo1/canli&mode=updinfo&song=%DEebnem%20%FD%F0%FC":                               "Şebnem ığü",
		"mode=updinfo&mount=radyo1_canli&charset=iso-8859-9&song=\xDDzmir \xFEark\xFD; 100% yerli": "İzmir şarkı; 100% yerli",
		"mount=/radyo1&mode=updinfo&artist=Tarkan&title=Kuzu+Kuzu":                                 "Tarkan - Kuzu Kuzu",
	} {
		if s := metadata(t, e, query); s != 200 {
			t.Fatalf("%s: status %d", query, s)
		}
		waitFor(t, want, func() bool {
			p.mu.Lock()
			defer p.mu.Unlock()
			return len(p.titles) > 0 && p.titles[len(p.titles)-1] == "StreamTitle='"+want+"';"
		})
	}
	p.check(t)
	r, err := http.Get("http://" + e.Addr() + "/status-json.xsl")
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var st struct {
		Icestats struct{ Source iceSource }
	}
	if err := json.NewDecoder(r.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	src := st.Icestats.Source
	if src.Listeners != 1 || src.Bitrate < 126 || src.Bitrate > 129 || !strings.HasSuffix(src.ListenURL, "/radyo1/canli") || src.Name != "Radyo Bir" {
		t.Fatalf("%+v", src)
	}
}

func TestBackupMountAndReturnKeepsConnection(t *testing.T) {
	t.Parallel()
	s := baseSnapshot()
	s.Stations[0].Mounts[0].FallbackMount = "yedek"
	s.Stations[0].Mounts[0].FallbackFile = "bekleme.mp3"
	e := startEngine(t, s, func(c *config.Engine) {
		os.MkdirAll(c.FallbackDir, 0o755)
		var b []byte
		for i := range uint32(100) {
			b = append(b, audio.SynthFrame(audio.MP3, 128, 3, i)...)
		}
		os.WriteFile(filepath.Join(c.FallbackDir, "bekleme.mp3"), b, 0o600)
	})
	main := broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	backup := broadcast(t, e, "/radyo1/yedek", audio.MP3, 2)
	p := listen(t, e, "/radyo1/canli", audio.MP3, true)
	waitFor(t, "main", func() bool { return p.heard(1) })
	main.stop()
	waitFor(t, "backup mount", func() bool { return p.heard(2) })
	backup.stop()
	waitFor(t, "backup file", func() bool { return p.heard(3) })
	broadcast(t, e, "/radyo1/canli", audio.MP3, 4)
	waitFor(t, "main again", func() bool { return p.heard(4) })
	p.check(t)
	// The file may already have been on air before the first source connected.
	if got := strings.TrimPrefix(fmt.Sprint(p.order), "[3 "); strings.TrimPrefix(got, "[") != "1 2 3 4]" {
		t.Fatal(p.order)
	}
}

func TestNoBackupClosesListener(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	b := broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	p := listen(t, e, "/radyo1/canli", audio.MP3, false)
	waitFor(t, "audio", func() bool { return p.heard(1) })
	b.stop()
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("listener still connected")
	}
	if r, _ := http.Get("http://" + e.Addr() + "/radyo1/canli"); r.StatusCode != 404 {
		t.Fatal(r.Status)
	}
}

func TestSlowListenerDoesNotAffectOthers(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), func(c *config.Engine) { c.SendBufferBytes = 4096; c.WriteTimeout = 3 })
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	slow := dial(t, e)
	slow.(*net.TCPConn).SetReadBuffer(4096)
	io.WriteString(slow, "GET /radyo1/canli HTTP/1.0\r\n\r\n") // never reads
	fast := listen(t, e, "/radyo1/canli", audio.MP3, false)
	m := e.lookup("/radyo1/canli")
	waitFor(t, "both connected", func() bool { return m.listenerCount() == 2 })
	waitFor(t, "slow listener dropped", func() bool { return m.listenerCount() == 1 })
	fast.check(t)
	var b bytes.Buffer
	e.writeMetrics(&b)
	if !strings.Contains(b.String(), `rsbs_listener_disconnects_total{reason="write_timeout"} 1`) {
		t.Fatal(b.String())
	}
}

func TestLaggingListenerSkipsToLive(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), func(c *config.Engine) { c.SendBufferBytes = 4096 })
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	c := dial(t, e)
	c.(*net.TCPConn).SetReadBuffer(4096)
	io.WriteString(c, "GET /radyo1/canli HTTP/1.0\r\n\r\n")
	m := e.lookup("/radyo1/canli")
	waitFor(t, "listener connected", func() bool { return m.listenerCount() == 1 && m.bytesOut.Load() >= 0 })
	time.Sleep(200 * time.Millisecond) // let the first write block
	// Push far more audio than the ring holds while the listener reads nothing.
	src := m.Source()
	var chunk []byte
	for i := range uint32(20) {
		chunk = append(chunk, audio.SynthFrame(audio.MP3, 128, 9, i)...)
	}
	ref, _ := m.Program().Ring.Get(m.Program().Ring.Head() - 1)
	for range 100 {
		cp := *ref
		cp.Data = chunk
		m.Push(src, &cp)
	}
	go io.Copy(io.Discard, c)
	waitFor(t, "skip", func() bool { return m.skipped.Load() > 0 })
	if m.listenerCount() != 1 {
		t.Fatal("lagging listener was dropped")
	}
}

func TestLimits(t *testing.T) {
	t.Parallel()
	s := baseSnapshot()
	s.Stations[0].MaxListeners = 2
	e := startEngine(t, s, nil)
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	for range 2 {
		listen(t, e, "/radyo1/canli", audio.MP3, false)
	}
	r, err := http.Get("http://" + e.Addr() + "/radyo1/canli")
	if err != nil || r.StatusCode != 503 {
		t.Fatal(err, r.Status)
	}
	if n := e.metrics.listeners.Load(); n != 2 {
		t.Fatal("rejected listener still counted:", n)
	}
}

func TestReloadKeepsListenersAndRemovesMounts(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	broadcast(t, e, "/radyo1/yedek", audio.MP3, 2)
	stay, leave := listen(t, e, "/radyo1/canli", audio.MP3, false), listen(t, e, "/radyo1/yedek", audio.MP3, false)
	s := baseSnapshot()
	s.Stations[0].Mounts = s.Stations[0].Mounts[:1]
	b, _ := json.Marshal(s)
	if err := e.ApplyJSON(b); err != nil {
		t.Fatal(err)
	}
	select {
	case <-leave.done:
	case <-time.After(3 * time.Second):
		t.Fatal("removed mount still plays")
	}
	time.Sleep(700 * time.Millisecond)
	stay.check(t)
	if _, err := config.LoadSnapshot(e.cfg.StationsFile); err != nil {
		t.Fatal("snapshot not stored:", err)
	}
	if e.ApplyJSON([]byte(`{"stations":[{"id":"BAD"}]}`)) == nil || e.lookup("/radyo1") == nil {
		t.Fatal("bad snapshot must be refused and leave the old one active")
	}
}

func TestAccessEventsHaveAllFieldsAndNoSecrets(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	b := broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	p := listen(t, e, "/radyo1/canli", audio.MP3, false)
	waitFor(t, "audio", func() bool { return p.heard(1) })
	metadata(t, e, "mount=/radyo1/canli&mode=updinfo&song=x&pass="+testPassword)
	p.resp.Body.Close()
	waitFor(t, "listener gone", func() bool { return e.metrics.listeners.Load() == 0 })
	b.stop()
	waitFor(t, "source gone", func() bool { return e.metrics.sources.Load() == 0 })
	e.Close()
	raw, _, err := e.access.Read(events.Cursor{}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(raw, []byte(testPassword)) {
		t.Fatal("password in access events")
	}
	closed := map[string]events.Access{}
	opened := map[string]bool{}
	for line := range bytes.Lines(raw) {
		var a events.Access
		if err := json.Unmarshal(line, &a); err != nil {
			t.Fatal(err)
		}
		if a.Phase == "open" {
			opened[a.ID] = true
			continue
		}
		closed[a.Service] = a
		if a.ServerID != "srv1" || a.SrcIP != "127.0.0.1" || a.SrcPort == 0 || a.DstIP != "127.0.0.1" || a.DstPort == 0 ||
			a.Start.IsZero() || a.End.Before(a.Start) || a.Method == "" || a.URL == "" || a.Status == 0 {
			t.Errorf("incomplete record: %+v", a)
		}
	}
	if l := closed["icecast"]; !opened[l.ID] || l.BytesSent == 0 || l.Reason != "client_gone" {
		t.Errorf("listener record: %+v", l)
	}
	if s := closed["source"]; !opened[s.ID] || s.BytesReceived == 0 || s.Account != "radyo1/source" {
		t.Errorf("source record: %+v", s)
	}
	if m := closed["metadata"]; m.Account != "radyo1/source" {
		t.Errorf("metadata record: %+v", m)
	}
}

func TestFixRequestLine(t *testing.T) {
	for in, want := range map[string]string{
		"SOURCE /a/b ICE/1.0\r\n":                   "SOURCE /a/b HTTP/1.0\r\n",
		"GET /admin/metadata?song=a b c HTTP/1.0\n": "GET /admin/metadata?song=a%20b%20c HTTP/1.0\r\n",
		"GET / HTTP/1.1\r\n":                        "GET / HTTP/1.1\r\n",
		"garbage\r\n":                               "garbage\r\n",
		"OPTIONS * HTTP/1.1\r\n":                    "OPTIONS * HTTP/1.1\r\n",
	} {
		if got := string(fixRequestLine([]byte(in))); got != want {
			t.Errorf("%q -> %q", in, got)
		}
	}
}

func TestInternalAPIIsReadOnlyOnLoopback(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	r, err := http.Get("http://" + e.InternalAddr() + "/metrics")
	if err != nil || r.StatusCode != 200 {
		t.Fatal(err)
	}
	req, _ := http.NewRequest("PUT", "http://"+e.InternalAddr()+"/v1/config", strings.NewReader("{}"))
	if r, err = http.DefaultClient.Do(req); err != nil || r.StatusCode != 404 {
		t.Fatal(err, r.Status)
	}
	if r, _ = http.Get("http://" + e.Addr() + "/metrics"); r.StatusCode != 404 {
		t.Fatal("metrics are public")
	}
	cfg := &config.Engine{Listen: []string{"127.0.0.1:0"}, Internal: "0.0.0.0:0", DataDir: t.TempDir()}
	cfg.SetDefaults(".")
	x, _ := New(cfg)
	defer x.Close()
	if x.Start() == nil {
		t.Fatal("public internal_listen accepted")
	}
}

func TestSlowRequestsAreCutOff(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	e.requestTime = 300 * time.Millisecond
	c := dial(t, e)
	io.WriteString(c, "POST /admin/metadata HTTP/1.1\r\nHost: x\r\nContent-Length: 5000\r\n\r\nmount=")
	start := time.Now()
	c.SetReadDeadline(start.Add(5 * time.Second))
	if _, err := io.Copy(io.Discard, c); err != nil || time.Since(start) < 250*time.Millisecond {
		t.Fatal("not closed by the server", err, time.Since(start))
	}
	// Streams are not limited.
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	p := listen(t, e, "/radyo1/canli", audio.MP3, false)
	time.Sleep(time.Second)
	p.check(t)
	select {
	case <-p.done:
		t.Fatal("listener was cut off")
	default:
	}
}

type fakeAccept struct {
	net.Listener
	from chan string
}

type fakeConn struct {
	net.Conn
	from string
}

func (c fakeConn) RemoteAddr() net.Addr { a, _ := net.ResolveTCPAddr("tcp", c.from); return a }
func (c fakeConn) Close() error         { return nil }
func (l fakeAccept) Accept() (net.Conn, error) {
	if a, ok := <-l.from; ok {
		return fakeConn{from: a}, nil
	}
	return nil, io.EOF
}

func TestConnectionsPerAddress(t *testing.T) {
	var open, refused atomic.Int64
	from := make(chan string, 100)
	l := &listener{Listener: fakeAccept{from: from}, max: 100, open: &open, refused: &refused, perIP: 2, ips: &addresses{},
		exempt: func(a netip.Addr) bool { return a == netip.MustParseAddr("192.0.2.9") }}
	for range 5 {
		from <- "192.0.2.1:1000"
		from <- "192.0.2.9:1000"
		from <- "127.0.0.1:1000"
	}
	var conns []net.Conn
	accept := func(want int) {
		t.Helper()
		for range want {
			c, err := l.Accept()
			if err != nil {
				t.Fatal(err)
			}
			conns = append(conns, c)
		}
		if len(from) > 0 && open.Load() != int64(len(conns)) {
			t.Fatal(open.Load(), len(conns))
		}
	}
	accept(12)
	conns[0].Close() // 192.0.2.1
	conns[0].Close()
	from <- "192.0.2.1:1001"
	accept(1)
	from <- "192.0.2.1:1002"
	close(from)
	if _, err := l.Accept(); err != io.EOF || refused.Load() != 4 || open.Load() != 12 {
		t.Fatal(err, refused.Load(), open.Load())
	}
}

func TestFailedRequestsDoNotFillTheDisk(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	for range junkPerMin + 20 {
		if s, _, _ := get(t, "http://"+e.Addr()+"/wp-login.php"); s != 404 {
			t.Fatal(s)
		}
	}
	e.Close()
	raw, _, _ := e.access.Read(events.Cursor{}, 1<<20)
	if n := bytes.Count(raw, []byte("wp-login")); n != junkPerMin || e.metrics.unlogged.Load() != 20 {
		t.Fatal(n, e.metrics.unlogged.Load())
	}
}
