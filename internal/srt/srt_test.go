package srt

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"math/rand/v2"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"sync/atomic"
	"testing"
	"time"
)

// serve opens a port and returns its address. hurt decides which packets get lost.
func serve(t *testing.T, handle func(*Request), hurt func(out bool, b []byte) bool) (string, *Listener) {
	u, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	u.SetReadBuffer(4 << 20)
	l := Listen(Config{Max: 4, Handle: handle, Send: func(to netip.AddrPort, b []byte) {
		if hurt == nil || !hurt(true, b) {
			u.WriteToUDPAddrPort(b, to)
		}
	}})
	t.Cleanup(func() { l.Close(); u.Close() })
	go func() {
		b := make([]byte, 2000)
		for {
			n, from, err := u.ReadFromUDPAddrPort(b)
			if err != nil {
				return
			}
			if hurt == nil || !hurt(false, b[:n]) {
				l.Packet(from, from, from, b[:n])
			}
		}
	}()
	return u.LocalAddr().String(), l
}

func readAll(c *Conn) (all []byte, err error) {
	for {
		b, err := c.Next(5 * time.Second)
		if err != nil {
			return all, err
		}
		all = append(all, b...)
	}
}

const secret = "correct-horse-battery"

func ffmpeg(t *testing.T, seconds, url string) *exec.Cmd {
	cmd := exec.Command("ffmpeg", "-v", "error", "-re", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=30", "-f", "lavfi", "-i", "sine=1000:r=48000", "-t", seconds,
		"-c:v", "libx264", "-preset", "ultrafast", "-b:v", "3M", "-minrate", "3M", "-maxrate", "3M", "-bufsize", "1M", "-g", "30", "-c:a", "aac", "-f", "mpegts", url)
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
	return cmd
}

func continuity(b []byte) (packets, breaks int) {
	next := map[int]byte{}
	for ; len(b) >= 188; b = b[188:] {
		if b[0] != 0x47 {
			return packets, -1
		}
		pid, cc := int(b[1]&0x1F)<<8|int(b[2]), b[3]&15
		if b[3]&0x10 == 0 || pid == 0x1FFF {
			continue
		}
		if n, ok := next[pid]; ok && n != cc {
			breaks++
		}
		next[pid] = (cc + 1) & 15
		packets++
	}
	return
}

func TestFFmpeg(t *testing.T) {
	for _, x := range []struct {
		name, options string
		loss          float64
	}{
		{"clean", "&pbkeylen=16", 0},
		{"AES-256, a tenth lost", "&pbkeylen=32&latency=1000000", 0.1},
	} {
		t.Run(x.name, func(t *testing.T) {
			t.Parallel()
			got := make(chan []byte, 1)
			var stats Stats
			on := atomic.Bool{}
			time.AfterFunc(4*time.Second, func() { on.Store(false) }) // what is lost just before the end cannot come again
			addr, _ := serve(t, func(r *Request) {
				if r.StreamID != "tv1" || !r.Encrypted() || r.Right("something else") {
					t.Error("request", r.StreamID, r.Encrypted())
				}
				c, err := r.Accept(secret)
				if err != nil {
					t.Error(err)
					return
				}
				on.Store(true)
				b, err := readAll(c)
				if err != io.EOF {
					t.Error("the end:", err)
				}
				stats = c.Stats()
				c.Close()
				got <- b
			}, func(out bool, b []byte) bool { return on.Load() && b[0] != 0x80 && rand.Float64() < x.loss })
			ffmpeg(t, "5", "srt://"+addr+"?streamid=tv1&passphrase="+secret+x.options).Wait()
			select {
			case b := <-got:
				n, breaks := continuity(b)
				t.Logf("%d packets, %d breaks, %+v", n, breaks, stats)
				if n < 5000 || breaks != 0 || stats.Lost != 0 || x.loss > 0 && stats.Again == 0 {
					t.Error("the stream is not complete")
				}
				if stats.RTT > 60*time.Millisecond {
					t.Error("round trip", stats.RTT)
				}
			case <-time.After(10 * time.Second):
				t.Fatal("no stream")
			}
		})
	}
}

func TestRefusal(t *testing.T) {
	addr, _ := serve(t, func(r *Request) {
		if !r.Encrypted() {
			r.Refuse(RejectUnsecure)
			return
		}
		if _, err := r.Accept(secret); !errors.Is(err, errSecret) {
			t.Error(err)
		}
	}, nil)
	for _, q := range []string{"", "&passphrase=wrongwrongwrong"} {
		start := time.Now()
		cmd := exec.Command("ffmpeg", "-v", "error", "-f", "lavfi", "-i", "anullsrc", "-t", "1", "-c:a", "aac", "-f", "mpegts", "srt://"+addr+"?streamid=tv1"+q)
		out, err := cmd.CombinedOutput()
		if err == nil || time.Since(start) > 2500*time.Millisecond { // not only the time limit of the encoder
			t.Error(q, err, time.Since(start), string(out))
		}
	}
}

// pair makes a connection without a network.
func pair(latency time.Duration) (*Conn, *[][]byte) {
	var sent [][]byte
	l := &Listener{started: time.Now(), conns: map[uint32]*Conn{}, peers: map[peerKey]*Conn{}}
	l.cfg.Send = func(_ netip.AddrPort, b []byte) { sent = append(sent, bytes.Clone(b)) }
	k := &keys{}
	return &Conn{l: l, keys: k, latency: latency, next: seqMask - 5, top: seqMask - 5, wait: map[uint32][]byte{}, more: make(chan struct{}), heard: time.Now(), sent: time.Now(), rateAt: time.Now()}, &sent
}

func dataPacket(seq uint32) []byte {
	b := be.AppendUint32(nil, seq)
	b = append(b, 0xC0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0, 1)
	return append(b, byte(seq))
}

// plain lets the tests below send without encryption.
func (c *Conn) plain(seq uint32, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	d := seqDiff(seq, c.top)
	if d >= 0 {
		if d > 0 {
			c.miss(span{c.top, seqAdd(seq, -1)}, now, false)
		}
		c.top = seqAdd(seq, 1)
	} else if seqDiff(seq, c.next) < 0 || !c.found(seq) {
		return
	}
	c.wait[seq] = []byte{byte(seq)}
	c.deliver()
}

func TestOrder(t *testing.T) {
	base := uint32(seqMask - 5)
	for round := range 300 {
		c, _ := pair(time.Second)
		rnd := rand.New(rand.NewPCG(1, uint64(round)))
		now := time.Now()
		var order []int
		for i := range 60 {
			order = append(order, i)
		}
		rnd.Shuffle(60, func(i, j int) { order[i], order[j] = order[j], order[i] })
		lost := map[int]bool{}
		for i := range 60 {
			lost[i] = rnd.IntN(5) == 0
		}
		lost[59] = false
		for _, i := range order {
			if !lost[i] {
				c.plain(seqAdd(base, i), now)
				c.plain(seqAdd(base, i), now) // twice
			}
		}
		c.mu.Lock()
		if round%2 == 0 {
			c.skip(now.Add(999 * time.Millisecond))
			c.skip(now.Add(1001 * time.Millisecond))
		} else { // the sender says so
			for i := range 60 {
				if lost[i] {
					c.drop(span{seqAdd(base, i), seqAdd(base, i)}, now)
				}
			}
		}
		c.mu.Unlock()
		var want, got []byte
		for i := range 60 {
			if !lost[i] {
				want = append(want, byte(seqAdd(base, i)))
			}
		}
		for _, b := range c.out {
			got = append(got, b...)
		}
		if !bytes.Equal(got, want) || len(c.lost) != 0 || len(c.wait) != 0 || c.next != c.top {
			t.Fatalf("round %d: %v, want %v; %d gaps", round, got, want, len(c.lost))
		}
	}
}

// The vector of RFC 3394, 4.1.
func TestUnwrap(t *testing.T) {
	h := func(s string) []byte { b, _ := hex.DecodeString(s); return b }
	b, err := unwrap(h("000102030405060708090A0B0C0D0E0F"), h("1FA68B0A8112B447AEF34BD8FB5A7B829D3E862371D2CFE5"))
	if err != nil || hex.EncodeToString(b) != "00112233445566778899aabbccddeeff" {
		t.Error(hex.EncodeToString(b), err)
	}
}

func FuzzPacket(f *testing.F) {
	from := netip.MustParseAddrPort("192.0.2.1:5000")
	hs := handshake{version: 5, kind: conclusion, id: 7, ext: []extension{{extHSReq, make([]byte, 12)}, {extStreamID, []byte("1vt\x00")}}}
	f.Add(hs.append(controlPacket(typeHandshake, 0, 0, 0, 0)), dataPacket(1))
	f.Add(append(controlPacket(typeDrop, 0, 1, 0, 1), 0x7F, 0xFF, 0xFF, 0xFA, 0, 0, 0, 9), append(controlPacket(typeUser, extKMReq, 0, 0, 1), make([]byte, 64)...))
	f.Fuzz(func(t *testing.T, a, b []byte) {
		l := Listen(Config{Max: 2, Send: func(netip.AddrPort, []byte) {}, Handle: func(r *Request) { r.Accept(secret) }})
		defer l.Close()
		c, _ := pair(time.Millisecond)
		c.l, c.id, c.to = l, 1, from
		l.mu.Lock()
		l.conns[1] = c
		l.mu.Unlock()
		if len(a) >= headerSize+32 {
			be.PutUint32(a[headerSize+28:], l.cookie(from, 0))
		}
		for range 2 {
			l.Packet(from, from, from, a)
			l.Packet(from, from, from, b)
			c.tick(time.Now().Add(10 * time.Millisecond))
		}
	})
}

// Working out a key takes some milliseconds, in which nobody else is served.
func TestManyKeys(t *testing.T) {
	km := make([]byte, 72)
	be.PutUint32(km, 0x12<<24|0x2029<<8|1)
	km[8], km[14], km[15] = 2, 4, 8
	c := &Conn{l: Listen(Config{Send: func(netip.AddrPort, []byte) {}}), pass: secret, keys: &keys{}}
	defer c.l.Close()
	begin := time.Now()
	for i := range 2000 {
		km[20] = byte(i)
		c.newKeys(km)
	}
	if d := time.Since(begin); d > 300*time.Millisecond {
		t.Error("2000 messages take", d)
	}
}
