//go:build linux

package engine

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"net"
	"net/netip"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/videolink"
)

// Every viewer gets all datagrams, whole and in order, whatever their sizes are.
func TestUDPSender(t *testing.T) {
	for _, together := range []bool{true, false} {
		u, err := net.ListenUDP("udp", nil)
		if err != nil {
			t.Fatal(err)
		}
		defer u.Close()
		s := newUDPSender(u)
		if !together {
			s.fails.Store(100) // as on a system that cannot do it
		}
		const viewers, each = 7, 400
		var peers []*net.UDPConn
		var got []chan []byte
		want := make([][][]byte, viewers)
		for range viewers {
			c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			c.SetReadBuffer(4 << 20)
			peers = append(peers, c)
			list := make(chan []byte, 2*each)
			got = append(got, list)
			go func() {
				defer close(list)
				for {
					b := make([]byte, 4096)
					n, err := c.Read(b)
					if err != nil {
						return
					}
					list <- b[:n]
				}
			}()
		}
		us := netip.MustParseAddrPort("127.0.0.1:9000")
		for i := range viewers * each {
			k := rand.IntN(viewers)
			size := 1200
			if rand.IntN(5) == 0 {
				size = 20 + rand.IntN(1300)
			}
			b := bytes.Repeat([]byte{byte(i)}, size)
			binary.BigEndian.PutUint32(b, uint32(i))
			want[k] = append(want[k], b)
			p := peers[k].LocalAddr().(*net.UDPAddr).AddrPort()
			s.add(videolink.Datagram{Peer: p, Client: p, Server: us, Data: b})
			if i%100 == 0 {
				s.flush()
				time.Sleep(time.Millisecond)
			}
		}
		s.close()
		for k, list := range got {
			for i, w := range want[k] {
				select {
				case b := <-list:
					if !bytes.Equal(b, w) {
						t.Fatalf("together %v: viewer %d, datagram %d of %d: %d bytes instead of %d", together, k, i, len(want[k]), len(b), len(w))
					}
				case <-time.After(2 * time.Second):
					t.Fatalf("together %v: viewer %d misses datagram %d of %d", together, k, i, len(want[k]))
				}
			}
		}
		if s.works.Load() != together {
			t.Errorf("sent together: %v instead of %v", s.works.Load(), together)
		}
	}
}
