package auth

import (
	"errors"
	"net/netip"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestHashAndVerify(t *testing.T) {
	h, err := HashPassword("gizli-şifre")
	if err != nil || !ValidHash(h) {
		t.Fatal(err, h)
	}
	v := NewVerifier()
	verify := func(h, pw string) bool { ok, _ := v.Verify(h, pw); return ok }
	for range 2 { // second round hits the cache
		if !verify(h, "gizli-şifre") || verify(h, "wrong") || verify("plain", "plain") {
			t.Fatal("verify")
		}
	}
	h2, _ := HashPassword("other")
	if verify(h2, "gizli-şifre") {
		t.Fatal("password accepted for another hash")
	}
}

var (
	ip1    = netip.MustParseAddr("2001:db8::1")
	ip1b   = netip.MustParseAddr("2001:db8::ffff") // the same /64
	ip2    = netip.MustParseAddr("192.0.2.1")
	limits = Limits{Pair: 3, Address: 6, Account: 6, Window: time.Minute}
)

func blocked(t *testing.T, g *Guard, ip netip.Addr, account string) bool {
	t.Helper()
	a, err := g.Begin(ip, account)
	if err == nil {
		a.Cancel()
	}
	return errors.Is(err, ErrBlocked)
}

func fail(t *testing.T, g *Guard, ip netip.Addr, account string, n int) {
	t.Helper()
	for i := range n {
		a, err := g.Begin(ip, account)
		if err != nil {
			t.Fatal(i, err)
		}
		a.Failed()
	}
}

func pass(t *testing.T, g *Guard, ip netip.Addr, account string) {
	t.Helper()
	a, err := g.Begin(ip, account)
	if err != nil {
		t.Fatal(err)
	}
	a.Passed()
}

func TestGuard(t *testing.T) {
	g := NewGuard(limits)
	fail(t, g, ip1, "a", 3)
	if !blocked(t, g, ip1b, "a") || blocked(t, g, ip2, "a") || blocked(t, g, ip1, "b") {
		t.Fatal("wrong scope")
	}
	// Logging in to another account changes nothing.
	pass(t, g, ip1, "b")
	if !blocked(t, g, ip1, "a") {
		t.Fatal("an own login has lifted the limit")
	}
	fail(t, g, ip1, "c", 3)
	if !blocked(t, g, ip1, "d") {
		t.Fatal("one address may guess at all accounts")
	}
	if blocked(t, g, ip1, "b") {
		t.Fatal("a known address is blocked by its neighbour")
	}
	if g2 := NewGuard(Limits{3, 6, 6, 50 * time.Millisecond}); true {
		fail(t, g2, ip1, "a", 3)
		time.Sleep(60 * time.Millisecond)
		if blocked(t, g2, ip1, "a") {
			t.Fatal("window did not expire")
		}
	}
}

func TestGuardAccountLimit(t *testing.T) {
	g := NewGuard(limits)
	pass(t, g, ip2, "a")
	fail(t, g, ip1, "a", 3)
	fail(t, g, netip.MustParseAddr("198.51.100.1"), "a", 3)
	if !blocked(t, g, netip.MustParseAddr("198.51.100.2"), "a") {
		t.Fatal("many addresses may guess at one account")
	}
	if blocked(t, g, ip2, "a") {
		t.Fatal("an attack locks out the owner")
	}
}

func TestGuardParallel(t *testing.T) {
	g := NewGuard(limits)
	var checked, refused atomic.Int32
	var wg sync.WaitGroup
	for range 50 {
		wg.Go(func() {
			a, err := g.Begin(ip1, "a")
			if err != nil {
				refused.Add(1)
				return
			}
			checked.Add(1)
			time.Sleep(20 * time.Millisecond)
			a.Failed()
		})
	}
	wg.Wait()
	if checked.Load() != 3 || refused.Load() != 47 {
		t.Fatalf("%d passwords checked, %d refused", checked.Load(), refused.Load())
	}
	// Many stations behind one address may connect at the same time.
	g = NewGuard(limits)
	for i := range 50 {
		wg.Go(func() {
			a, err := g.Begin(ip1, string(rune('A'+i)))
			if err != nil {
				t.Error(err)
				return
			}
			time.Sleep(5 * time.Millisecond)
			a.Passed()
		})
	}
	wg.Wait()
	if len(g.count) != 0 {
		t.Fatal("counters left", len(g.count))
	}
}

func TestGuardRemembersAcrossRestarts(t *testing.T) {
	path := t.TempDir() + "/known.json"
	open := func() *Guard {
		g := NewGuard(limits)
		g.Remember(path, []byte("key"))
		return g
	}
	pass(t, open(), ip2, "a")
	b, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(b), ip2.String()) {
		t.Fatalf("%s %v", b, err)
	}
	for _, g := range []*Guard{open(), open().With(Limits{3, 6, 6, time.Hour})} {
		fail(t, g, ip1, "a", 3)
		fail(t, g, netip.MustParseAddr("198.51.100.1"), "a", 3)
		if !blocked(t, g, netip.MustParseAddr("198.51.100.2"), "a") || blocked(t, g, ip2, "a") {
			t.Fatal("the attack during a restart locks out the owner")
		}
	}
}
