package engine

import (
	"net"
	"net/netip"
	"runtime"
	"sync"
	"sync/atomic"

	"rootstation.com/broadcast-server/internal/videolink"
)

// Viewers by WebRTC need tens of thousands of datagrams per second. One system
// call for each would be too slow, so those of one viewer go to the system
// together, and several goroutines share the viewers.

const (
	maxSegments = 64      // in one system call
	maxSegmentB = 60_000  // bytes of them
	batchBytes  = 1 << 17 // that wait for one goroutine
)

type udpItem struct {
	peer netip.AddrPort
	from netip.Addr // our side, not valid if it does not matter
	at   int        // in the data
	size int
	next int // of the same peer
}

type udpBatch struct {
	list []udpItem
	data []byte
}

type udpSender struct {
	u     *net.UDPConn
	in    []chan *udpBatch
	next  []*udpBatch
	free  sync.Pool
	works atomic.Bool // sending together
	fails atomic.Int32
}

func newUDPSender(u *net.UDPConn) *udpSender {
	s := &udpSender{u: u, free: sync.Pool{New: func() any { return new(udpBatch) }}}
	for range min(runtime.GOMAXPROCS(0), 6) {
		c := make(chan *udpBatch, 4)
		s.in = append(s.in, c)
		go s.work(c, again(u))
	}
	s.next = make([]*udpBatch, len(s.in))
	return s
}

// again returns the same socket once more. The net package lets only one
// goroutine write to a connection at a time.
func again(u *net.UDPConn) *net.UDPConn {
	f, err := u.File()
	if err != nil {
		return u
	}
	defer f.Close()
	c, err := net.FilePacketConn(f)
	if err != nil {
		return u
	}
	return c.(*net.UDPConn)
}

func (s *udpSender) close() {
	s.flush()
	for _, c := range s.in {
		close(c)
	}
}

// add takes a datagram. It may wait until flush is called.
func (s *udpSender) add(d videolink.Datagram) {
	ip := d.Peer.Addr().As16()
	k := (uint(d.Peer.Port()) ^ uint(ip[15]) ^ uint(ip[13])<<3 ^ uint(ip[7])<<5) % uint(len(s.in)) // a viewer stays with one goroutine
	b := s.next[k]
	if b == nil {
		b = s.free.Get().(*udpBatch)
		s.next[k] = b
	}
	x := udpItem{peer: d.Peer, at: len(b.data), size: len(d.Data), next: -1}
	if d.Peer == d.Client { // from the address that the other side has reached; behind a proxy it is not ours
		x.from = d.Server.Addr()
	}
	b.list, b.data = append(b.list, x), append(b.data, d.Data...)
	if len(b.data) >= batchBytes {
		s.in[k] <- b
		s.next[k] = nil
	}
}

func (s *udpSender) flush() {
	for k, b := range s.next {
		if b != nil {
			s.in[k] <- b
			s.next[k] = nil
		}
	}
}

func (s *udpSender) work(in chan *udpBatch, u *net.UDPConn) {
	if u != s.u {
		defer u.Close()
	}
	last := map[netip.AddrPort]int{} // item of a peer
	var first []int
	run := make([]byte, 0, maxSegmentB+2048)
	for b := range in {
		clear(last)
		first = first[:0]
		for i := range b.list {
			p := b.list[i].peer
			if k, ok := last[p]; ok {
				b.list[k].next = i
			} else {
				first = append(first, i)
			}
			last[p] = i
		}
		for _, i := range first {
			for i >= 0 {
				// Datagrams of the same size, and one shorter at the end, can go together.
				x := b.list[i]
				run = append(run[:0], b.data[x.at:x.at+x.size]...)
				from, n := i, 1
				for i = x.next; i >= 0 && n < maxSegments; i = b.list[i].next {
					y := b.list[i]
					if y.size > x.size || y.from != x.from || len(run)+y.size > maxSegmentB || len(run) != n*x.size || !s.works.Load() && s.fails.Load() > 20 {
						break
					}
					run = append(run, b.data[y.at:y.at+y.size]...)
					n++
				}
				s.send(u, b, from, n, run)
			}
		}
		b.list, b.data = b.list[:0], b.data[:0]
		s.free.Put(b)
	}
}

// send writes n datagrams of a peer, beginning with item i. run holds their data.
func (s *udpSender) send(u *net.UDPConn, b *udpBatch, i, n int, run []byte) {
	x := b.list[i]
	var oob []byte
	if x.from.IsValid() {
		oob = fromAddr(u, x.from)
	}
	if n > 1 {
		_, _, err := u.WriteMsgUDPAddrPort(run, withSegments(oob, x.size), x.peer)
		if err == nil {
			s.works.Store(true)
			return
		}
		if !segmentsRefused(err) {
			return
		}
		s.fails.Add(1)
	}
	for ; n > 0; n-- {
		x := b.list[i]
		data := b.data[x.at : x.at+x.size]
		if _, _, err := u.WriteMsgUDPAddrPort(data, oob, x.peer); err != nil && oob != nil {
			u.WriteToUDPAddrPort(data, x.peer)
		}
		i = x.next
	}
}
