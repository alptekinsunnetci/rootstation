package archive

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"time"

	"github.com/digitorus/pkcs7"
	"github.com/digitorus/timestamp"
)

// requestStamp asks an RFC 3161 service for a token over the SHA-256 of data.
func requestStamp(ctx context.Context, url, user, password string, data []byte) ([]byte, error) {
	sum := sha256.Sum256(data)
	nonce, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 63))
	if err != nil {
		return nil, err
	}
	q := timestamp.Request{HashAlgorithm: crypto.SHA256, HashedMessage: sum[:], Nonce: nonce, Certificates: true}
	body, err := q.Marshal()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, errors.New("invalid address of the timestamp service")
	}
	req.Header.Set("Content-Type", "application/timestamp-query")
	if user != "" {
		req.SetBasicAuth(user, password)
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("timestamp service: %w", err)
	}
	defer r.Body.Close()
	b, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return nil, fmt.Errorf("timestamp service: %w", err)
	}
	if r.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("timestamp service answered %s", r.Status)
	}
	ts, err := timestamp.ParseResponse(b)
	if err != nil {
		return nil, fmt.Errorf("timestamp service: %w", err)
	}
	if ts.Nonce == nil || ts.Nonce.Cmp(nonce) != 0 {
		return nil, errors.New("timestamp service: the answer belongs to another request")
	}
	if _, err := checkStamp(ts.RawToken, data, nil); err != nil {
		return nil, err
	}
	return ts.RawToken, nil
}

// Stamp is the content of a verified token.
type Stamp struct {
	Time    time.Time `json:"time"`
	Signer  string    `json:"signer"`
	Trusted bool      `json:"trusted"` // the certificate chain leads to one of the given roots
}

// checkStamp verifies the signature of a token and that it covers data.
func checkStamp(token, data []byte, roots *x509.CertPool) (*Stamp, error) {
	ts, err := timestamp.Parse(token)
	if err != nil {
		return nil, fmt.Errorf("timestamp unreadable: %w", err)
	}
	h := ts.HashAlgorithm
	if !h.Available() || h == crypto.SHA1 || h == crypto.MD5 {
		return nil, errors.New("timestamp uses an unsuitable hash")
	}
	d := h.New()
	d.Write(data)
	if !bytes.Equal(d.Sum(nil), ts.HashedMessage) {
		return nil, errors.New("the timestamp belongs to different data")
	}
	p7, err := pkcs7.Parse(token)
	if err != nil {
		return nil, fmt.Errorf("timestamp unreadable: %w", err)
	}
	if err := p7.Verify(); err != nil {
		return nil, fmt.Errorf("timestamp signature: %w", err)
	}
	cert := p7.GetOnlySigner()
	if cert == nil {
		return nil, errors.New("timestamp has no single signer")
	}
	s := &Stamp{Time: ts.Time.UTC(), Signer: cert.Subject.String()}
	if roots != nil {
		inter := x509.NewCertPool()
		for _, c := range p7.Certificates {
			inter.AddCert(c)
		}
		_, err := cert.Verify(x509.VerifyOptions{Roots: roots, Intermediates: inter, CurrentTime: ts.Time, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageTimeStamping}})
		s.Trusted = err == nil
	}
	return s, nil
}
