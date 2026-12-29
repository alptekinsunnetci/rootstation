// Package auth hashes passwords and limits failed attempts.
package auth

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/argon2"
)

const (
	argonMemory  = 19 * 1024 // KiB
	argonTime    = 2
	argonThreads = 1
	maxPassword  = 256
)

// HashPassword returns an Argon2id hash in PHC format.
func HashPassword(pw string) (string, error) {
	if pw == "" || len(pw) > maxPassword {
		return "", errors.New("password must have 1 to 256 bytes")
	}
	salt := make([]byte, 16)
	rand.Read(salt)
	key := argon2.IDKey([]byte(pw), salt, argonTime, argonMemory, argonThreads, 32)
	e := base64.RawStdEncoding.EncodeToString
	return fmt.Sprintf("$argon2id$v=19$m=%d,t=%d,p=%d$%s$%s", argonMemory, argonTime, argonThreads, e(salt), e(key)), nil
}

type phc struct {
	mem, time uint32
	threads   uint8
	salt, key []byte
}

func parsePHC(h string) (p phc, err error) {
	bad := errors.New("not an argon2id hash")
	f := strings.Split(h, "$")
	if len(f) != 6 || f[1] != "argon2id" || f[2] != "v=19" {
		return p, bad
	}
	if _, err := fmt.Sscanf(f[3], "m=%d,t=%d,p=%d", &p.mem, &p.time, &p.threads); err != nil {
		return p, bad
	}
	if p.mem < 8 || p.mem > 256*1024 || p.time < 1 || p.time > 10 || p.threads < 1 {
		return p, bad
	}
	d := base64.RawStdEncoding.DecodeString
	if p.salt, err = d(f[4]); err != nil {
		return p, bad
	}
	if p.key, err = d(f[5]); err != nil || len(p.key) < 16 || len(p.key) > 64 {
		return p, bad
	}
	return p, nil
}

// ValidHash reports whether h can be used with Verify.
func ValidHash(h string) bool { _, err := parsePHC(h); return err == nil }

// ErrBusy means that too many passwords are being checked at the moment.
var ErrBusy = errors.New("too many logins at the same time, try again")

const (
	maxWait     = 5 * time.Second // for a free slot
	rememberFor = 24 * time.Hour
)

// Verifier checks passwords. Argon2 is deliberately slow and memory hungry, so
// it bounds parallel work and remembers successes under a random in-memory key.
type Verifier struct {
	key  [32]byte
	slot chan struct{}
	mu   sync.Mutex
	ok   map[[32]byte]time.Time
}

func NewVerifier() *Verifier {
	v := &Verifier{slot: make(chan struct{}, 4), ok: map[[32]byte]time.Time{}}
	rand.Read(v.key[:])
	return v
}

// Verify reports whether pw belongs to hash. The error is ErrBusy or nil.
func (v *Verifier) Verify(hash, pw string) (bool, error) {
	if len(pw) > maxPassword {
		return false, nil
	}
	p, err := parsePHC(hash)
	if err != nil {
		return false, nil
	}
	mac := hmac.New(sha256.New, v.key[:])
	mac.Write([]byte(hash + "\x00" + pw))
	id := [32]byte(mac.Sum(nil))
	now := time.Now()
	v.mu.Lock()
	if exp, hit := v.ok[id]; hit && now.Before(exp) {
		v.ok[id] = now.Add(rememberFor)
		v.mu.Unlock()
		return true, nil
	}
	v.mu.Unlock()
	t := time.NewTimer(maxWait)
	defer t.Stop()
	select {
	case v.slot <- struct{}{}:
	case <-t.C:
		return false, ErrBusy
	}
	key := argon2.IDKey([]byte(pw), p.salt, p.time, p.mem, p.threads, uint32(len(p.key)))
	<-v.slot
	if subtle.ConstantTimeCompare(key, p.key) != 1 {
		return false, nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(v.ok) >= 10000 {
		clear(v.ok)
	}
	v.ok[id] = now.Add(rememberFor)
	return true, nil
}

// Key groups IPv6 addresses by /64, because one customer owns all of it.
func Key(a netip.Addr) netip.Prefix {
	a = a.Unmap()
	bits := 32
	if a.Is6() {
		bits = 64
	}
	p, _ := a.Prefix(bits)
	return p
}
