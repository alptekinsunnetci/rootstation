package panel

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base32"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net/url"
	"os"
	"strings"
	"time"
)

// box encrypts secrets that must be readable again, such as the MaxMind key.
// The key lives in a file outside the database.
type box struct {
	aead cipher.AEAD
	hash []byte // key for hashes that must not be guessed
}

func openBox(path string) (*box, error) {
	key, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		key = make([]byte, 32)
		rand.Read(key)
		err = os.WriteFile(path, key, 0o600)
	}
	if err != nil {
		return nil, err
	}
	if len(key) != 32 {
		return nil, fmt.Errorf("%s must contain 32 bytes", path)
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(b)
	h := hmac.New(sha256.New, key)
	h.Write([]byte("hash"))
	return &box{g, h.Sum(nil)}, err
}

func (b *box) seal(s string) string {
	if s == "" {
		return ""
	}
	n := make([]byte, b.aead.NonceSize())
	rand.Read(n)
	return base64.StdEncoding.EncodeToString(b.aead.Seal(n, n, []byte(s), nil))
}

func (b *box) open(s string) (string, error) {
	if s == "" {
		return "", nil
	}
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(raw) < b.aead.NonceSize() {
		return "", errors.New("damaged secret")
	}
	n := b.aead.NonceSize()
	p, err := b.aead.Open(nil, raw[:n], raw[n:], nil)
	return string(p), err
}

var b32 = base32.StdEncoding.WithPadding(base32.NoPadding)

// randomToken returns n characters of lower-case base32, 5 bits each.
func randomToken(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return strings.ToLower(b32.EncodeToString(b))[:n]
}

func tokenHash(t string) []byte { h := sha256.Sum256([]byte(t)); return h[:] }

const totpStep = 30

func totpCode(secret string, step int64) (string, error) {
	key, err := b32.DecodeString(strings.ToUpper(secret))
	if err != nil {
		return "", err
	}
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step))
	m := hmac.New(sha1.New, key) // RFC 6238 default, the only one all apps support
	m.Write(msg[:])
	s := m.Sum(nil)
	o := s[len(s)-1] & 15
	return fmt.Sprintf("%06d", (binary.BigEndian.Uint32(s[o:])&0x7fffffff)%1000000), nil
}

// checkTOTP returns the matched time step, which must be newer than last so
// that a code works only once.
func checkTOTP(secret, code string, last int64, now time.Time) (int64, bool) {
	code = strings.ReplaceAll(code, " ", "")
	cur := now.Unix() / totpStep
	for _, s := range []int64{cur, cur - 1, cur + 1} {
		want, err := totpCode(secret, s)
		if err == nil && s > last && hmac.Equal([]byte(want), []byte(code)) {
			return s, true
		}
	}
	return 0, false
}

func totpURI(secret, email string) string {
	return "otpauth://totp/" + url.PathEscape("rootStation:"+email) + "?secret=" + strings.ToUpper(secret) + "&issuer=rootStation"
}
