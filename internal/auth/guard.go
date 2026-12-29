package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"log/slog"
	"maps"
	"net/netip"
	"os"
	"sync"
	"time"
)

// ErrBlocked means that there were too many wrong passwords.
var ErrBlocked = errors.New("too many failed attempts, try again later")

// Limits are the wrong passwords allowed within the window.
type Limits struct {
	Pair    int // from one address for one account
	Address int // from one address for all accounts
	Account int // for one account from all addresses
	Window  time.Duration
}

// Guard limits guessing. Every attempt is counted before the password is
// checked, so parallel requests gain nothing. An address that has logged in to
// an account before is not affected by what others do: neither by an attack on
// the account nor by a neighbour with a wrong password.
type Guard struct {
	Limits
	mu    sync.Mutex
	count map[string]*counter
	known map[string]time.Time // by id of the pair
	path  string               // file for known, or empty
	key   []byte
}

type counter struct {
	failed, open int
	since        time.Time // first failure
}

const (
	maxCounters = 100000
	knownFor    = 30 * 24 * time.Hour
)

func NewGuard(l Limits) *Guard {
	return &Guard{Limits: l, count: map[string]*counter{}, known: map[string]time.Time{}}
}

// Remember keeps the known addresses in a file, so that an attack during a
// restart locks nobody out. The file holds hashes with key, not addresses.
func (g *Guard) Remember(path string, key []byte) {
	g.path, g.key = path, key
	b, err := os.ReadFile(path)
	if err == nil {
		err = json.Unmarshal(b, &g.known)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.Warn("known addresses not readable", "file", path, "err", err)
	}
	if g.known == nil {
		g.known = map[string]time.Time{}
	}
}

// With returns a guard with other limits that knows the same addresses.
func (g *Guard) With(l Limits) *Guard {
	g.mu.Lock()
	defer g.mu.Unlock()
	n := NewGuard(l)
	n.path, n.key, n.known = g.path, g.key, maps.Clone(g.known)
	return n
}

func (g *Guard) id(pair string) string {
	h := hmac.New(sha256.New, g.key)
	h.Write([]byte(pair))
	return hex.EncodeToString(h.Sum(nil))
}

// save must be called with the lock held.
func (g *Guard) save(now time.Time) {
	if g.path == "" {
		return
	}
	maps.DeleteFunc(g.known, func(_ string, t time.Time) bool { return !now.Before(t) })
	b, err := json.Marshal(g.known)
	if err == nil {
		if err = os.WriteFile(g.path+".tmp", b, 0o600); err == nil {
			err = os.Rename(g.path+".tmp", g.path)
		}
	}
	if err != nil {
		slog.Warn("known addresses not saved", "file", g.path, "err", err)
	}
}

// Attempt is one password check. Exactly one of its methods must be called.
type Attempt struct {
	g     *Guard
	pair  string
	keys  []string
	ended bool
}

// Begin asks for permission to check a password. While as many checks are
// running as attempts are left, it waits for them. The error is ErrBlocked,
// ErrBusy or nil.
func (g *Guard) Begin(ip netip.Addr, account string) (*Attempt, error) {
	from := Key(ip).String()
	a := &Attempt{g: g, pair: "p|" + from + "|" + account}
	for end := time.Now().Add(maxWait); ; time.Sleep(20 * time.Millisecond) {
		err := g.begin(a, from, account)
		if err != ErrBusy || time.Now().After(end) {
			if err != nil {
				return nil, err
			}
			return a, nil
		}
	}
}

func (g *Guard) begin(a *Attempt, from, account string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	a.keys = append(a.keys[:0], a.pair)
	limits := []int{g.Pair}
	if !now.Before(g.known[g.id(a.pair)]) {
		a.keys = append(a.keys, "i|"+from, "a|"+account)
		limits = append(limits, g.Address, g.Account)
	}
	var err error
	for i, k := range a.keys {
		c := g.count[k]
		if c == nil {
			continue
		}
		if now.Sub(c.since) >= g.Window {
			c.failed = 0
		}
		if c.failed >= limits[i] {
			return ErrBlocked
		}
		if c.failed+c.open >= limits[i] {
			err = ErrBusy
		}
	}
	if err != nil {
		return err
	}
	g.makeRoom(now)
	for _, k := range a.keys {
		c := g.count[k]
		if c == nil {
			c = &counter{}
			g.count[k] = c
		}
		c.open++
	}
	return nil
}

func (g *Guard) makeRoom(now time.Time) {
	if len(g.count) < maxCounters {
		return
	}
	for k, c := range g.count {
		if c.open == 0 && now.Sub(c.since) >= g.Window {
			delete(g.count, k)
		}
	}
	for k, c := range g.count { // in random order
		if len(g.count) < maxCounters*9/10 {
			break
		}
		if c.open == 0 {
			delete(g.count, k)
		}
	}
}

// Failed counts a wrong password.
func (a *Attempt) Failed() {
	a.end(func(c *counter) {
		now := time.Now()
		if c.failed == 0 || now.Sub(c.since) >= a.g.Window {
			c.failed, c.since = 0, now
		}
		c.failed++
	})
}

// Passed forgets the attempt and remembers the address for this account.
// Earlier failures keep counting: owning one account must not help to guess
// the password of another.
func (a *Attempt) Passed() {
	a.end(nil)
	a.g.mu.Lock()
	defer a.g.mu.Unlock()
	if len(a.g.known) >= maxCounters {
		clear(a.g.known)
	}
	delete(a.g.count, a.pair)
	id, now := a.g.id(a.pair), time.Now()
	if now.Add(knownFor - 24*time.Hour).After(a.g.known[id]) { // once a day is enough
		a.g.known[id] = now.Add(knownFor)
		a.g.save(now)
	}
}

// Cancel forgets the attempt; the password was not checked.
func (a *Attempt) Cancel() { a.end(nil) }

func (a *Attempt) end(f func(*counter)) {
	if a.ended {
		return
	}
	a.ended = true
	a.g.mu.Lock()
	defer a.g.mu.Unlock()
	for _, k := range a.keys {
		if c := a.g.count[k]; c != nil {
			if c.open = max(c.open-1, 0); f != nil {
				f(c)
			}
			if c.open == 0 && c.failed == 0 {
				delete(a.g.count, k)
			}
		}
	}
}
