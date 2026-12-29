// Package cluster holds what servers of one installation need to trust each
// other: self-made certificates that are pinned by fingerprint, and tokens.
package cluster

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"os"
	"strings"
	"time"
)

// DefaultPort is where engines talk to each other and to the panel.
const DefaultPort = "8444"

// Identity is the certificate of one engine. Its lifetime does not matter,
// because the other side compares the fingerprint.
type Identity struct {
	Cert        tls.Certificate
	Fingerprint string
}

func writeSecret(path string, b []byte) error {
	tmp := path + ".new"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// LoadIdentity reads the certificate in path or makes one.
func LoadIdentity(path string) (*Identity, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if b, err = newCertificate(); err == nil {
			err = writeSecret(path, b)
		}
	}
	if err != nil {
		return nil, err
	}
	c, err := tls.X509KeyPair(b, b)
	if err != nil {
		return nil, err
	}
	return &Identity{c, fingerprint(c.Certificate[0])}, nil
}

func newCertificate() ([]byte, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 120))
	if err != nil {
		return nil, err
	}
	t := &x509.Certificate{SerialNumber: serial, Subject: pkix.Name{CommonName: "rootStation engine"},
		NotBefore: time.Now().Add(-24 * time.Hour), NotAfter: time.Now().AddDate(30, 0, 0)}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	k, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, err
	}
	return append(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: k})...), nil
}

func fingerprint(der []byte) string { h := sha256.Sum256(der); return hex.EncodeToString(h[:]) }

// NewToken returns 256 random bits.
func NewToken() string {
	b := make([]byte, 32)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// LoadToken reads the token in path or makes one.
func LoadToken(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		b = []byte(NewToken())
		err = writeSecret(path, b)
	}
	t := strings.TrimSpace(string(b))
	if err == nil && len(t) != 64 {
		err = errors.New(path + " does not contain a token")
	}
	return t, err
}

// TokenHash is what the accepting side stores. Tokens are random, so a plain
// hash is enough.
func TokenHash(t string) string { h := sha256.Sum256([]byte(t)); return hex.EncodeToString(h[:]) }

// ArchiveToken is a weaker token made from a control token: it only opens the
// traffic records.
func ArchiveToken(control string) string {
	m := hmac.New(sha256.New, []byte(control))
	m.Write([]byte("archive5651"))
	return hex.EncodeToString(m.Sum(nil))
}

// Bearer returns the token of a request.
func Bearer(r *http.Request) string {
	t, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	return t
}

// Match compares a token with a stored hash.
func Match(token, hash string) bool {
	return len(hash) == 64 && subtle.ConstantTimeCompare([]byte(TokenHash(token)), []byte(hash)) == 1
}

// Peer is another engine: where it is, what it must prove and what it expects.
type Peer struct {
	Address     string `json:"address"` // host:port
	Fingerprint string `json:"fingerprint"`
	Token       string `json:"token"`
}

type bearer struct {
	token string
	next  http.RoundTripper
}

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme = "https"
	r.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(r)
}

// Client connects to p whatever the host in the URL is. It accepts no other
// certificate than the pinned one. A zero timeout is for streams.
func (p Peer) Client(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: bearer{p.Token, &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{Timeout: 4 * time.Second, KeepAlive: 15 * time.Second}).DialContext(ctx, "tcp", p.Address)
			},
			TLSHandshakeTimeout: 5 * time.Second, ResponseHeaderTimeout: 10 * time.Second, IdleConnTimeout: time.Minute, MaxIdleConnsPerHost: 64,
			TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true, // checked by fingerprint instead
				VerifyConnection: func(s tls.ConnectionState) error {
					if len(s.PeerCertificates) == 0 || subtle.ConstantTimeCompare([]byte(fingerprint(s.PeerCertificates[0].Raw)), []byte(p.Fingerprint)) != 1 {
						return errors.New("the server has another certificate than expected")
					}
					return nil
				}},
		}}}
}

// Join is what a new edge server tells the administrator.
type Join struct {
	ID string `json:"id"`
	Peer
}

const joinPrefix = "rsbs1."

// Code is one line to paste into the panel. It is a secret.
func (j Join) Code() string {
	b, _ := json.Marshal(j)
	return joinPrefix + base64.RawURLEncoding.EncodeToString(b)
}

// ParseCode reads a join code.
func ParseCode(s string) (j Join, err error) {
	rest, ok := strings.CutPrefix(strings.Join(strings.Fields(s), ""), joinPrefix)
	b, err := base64.RawURLEncoding.DecodeString(rest)
	if !ok || err != nil || json.Unmarshal(b, &j) != nil || j.ID == "" || !ValidAddress(j.Address) || len(j.Fingerprint) != 64 || len(j.Token) != 64 {
		return j, errors.New("this is not a complete join code")
	}
	return j, nil
}

// ValidAddress reports whether s is host:port.
func ValidAddress(s string) bool {
	h, p, err := net.SplitHostPort(s)
	return err == nil && h != "" && p != "" && !strings.ContainsAny(h, "/@ ")
}
