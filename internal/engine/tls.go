package engine

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/caddyserver/certmagic"
	"go.uber.org/zap"

	"rootstation.com/broadcast-server/internal/config"
)

// certManager obtains and renews certificates. The renewal time comes from the
// CA (ARI, RFC 9773); a new certificate only affects new connections.
type certManager struct {
	static *tls.Certificate
	cache  *certmagic.Cache
	magic  *certmagic.Config
	issuer *certmagic.ACMEIssuer
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	started bool
	domains []string
	errs    map[string]certError
}

type certError struct {
	at  time.Time
	msg string
}

func newCertManager(cfg *config.Engine) (*certManager, error) {
	c := &certManager{errs: map[string]certError{}}
	c.ctx, c.cancel = context.WithCancel(context.Background())
	if cfg.TLS.CertFile != "" {
		cert, err := tls.LoadX509KeyPair(cfg.TLS.CertFile, cfg.TLS.KeyFile)
		if err != nil {
			return nil, err
		}
		c.static = &cert
		return c, nil
	}
	dir := filepath.Join(cfg.DataDir, "certs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	c.cache = certmagic.NewCache(certmagic.CacheOptions{
		GetConfigForCert: func(certmagic.Certificate) (*certmagic.Config, error) { return c.magic, nil },
		Logger:           zap.NewNop(),
	})
	c.magic = certmagic.New(c.cache, certmagic.Config{
		Storage: &certmagic.FileStorage{Path: dir}, Logger: zap.NewNop(), OnEvent: c.onEvent, CertSelection: newestCert{},
	})
	tmpl := certmagic.ACMEIssuer{CA: certmagic.LetsEncryptProductionCA, Agreed: true, Logger: zap.NewNop()}
	if cfg.TLS.CA != "" {
		tmpl.CA = cfg.TLS.CA
	}
	if cfg.TLS.CARootFile != "" {
		pem, err := os.ReadFile(cfg.TLS.CARootFile)
		if err != nil {
			return nil, err
		}
		tmpl.TrustedRoots = x509.NewCertPool()
		if !tmpl.TrustedRoots.AppendCertsFromPEM(pem) {
			return nil, errors.New("acme_root_file contains no certificate")
		}
	}
	c.issuer = certmagic.NewACMEIssuer(c.magic, tmpl)
	c.magic.Issuers = []certmagic.Issuer{c.issuer}
	return c, nil
}

// newestCert prefers the certificate issued last: after renew the cache still
// holds the one before it.
type newestCert struct{}

func (newestCert) SelectCertificate(h *tls.ClientHelloInfo, choices []certmagic.Certificate) (certmagic.Certificate, error) {
	if len(choices) > 1 {
		choices = slices.Clone(choices)
		slices.SortStableFunc(choices, func(a, b certmagic.Certificate) int { return b.Leaf.NotBefore.Compare(a.Leaf.NotBefore) })
	}
	return certmagic.DefaultCertificateSelector(h, choices)
}

func (c *certManager) onEvent(_ context.Context, event string, data map[string]any) error {
	name, _ := data["identifier"].(string)
	switch event {
	case "cert_obtained":
		slog.Info("certificate obtained", "domain", name, "renewal", data["renewal"])
		c.mu.Lock()
		delete(c.errs, name)
		c.mu.Unlock()
	case "cert_failed":
		err, _ := data["error"].(error)
		if err == nil {
			err = errors.New("unknown error")
		}
		slog.Error("certificate request failed", "domain", name, "err", err)
		c.mu.Lock()
		c.errs[name] = certError{time.Now(), err.Error()}
		c.mu.Unlock()
	}
	return nil
}

func (c *certManager) tlsConfig() *tls.Config {
	if c.static != nil {
		return &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*c.static}, NextProtos: []string{"http/1.1"}}
	}
	t := c.magic.TLSConfig()
	t.MinVersion = tls.VersionTLS12
	// Streams take over their connection, which HTTP/2 does not allow.
	t.NextProtos = append([]string{"http/1.1"}, slices.DeleteFunc(t.NextProtos, func(s string) bool { return s == "h2" || s == "http/1.1" })...)
	return t
}

func (c *certManager) challengeHandler(next http.Handler) http.Handler {
	if c.static != nil {
		return next
	}
	return c.issuer.HTTPChallengeHandler(next)
}

// start is called when the ports are open, because the CA connects back to them.
func (c *certManager) start(t config.TLS) {
	c.mu.Lock()
	c.started = true
	c.mu.Unlock()
	c.manage(t)
}

func (c *certManager) manage(t config.TLS) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.started || c.static != nil {
		return
	}
	var fresh, gone []string
	want := t.Domains()
	for _, d := range want {
		if !slices.Contains(c.domains, d) {
			fresh = append(fresh, d)
		}
	}
	for _, d := range c.domains {
		if !slices.Contains(want, d) {
			gone = append(gone, d)
		}
	}
	c.domains = want
	c.issuer.Email = t.Email
	if len(gone) > 0 {
		var subjects []certmagic.SubjectIssuer
		for _, d := range gone {
			subjects = append(subjects, certmagic.SubjectIssuer{Subject: d})
			delete(c.errs, d)
		}
		c.cache.RemoveManaged(subjects)
	}
	if len(fresh) > 0 {
		if err := c.magic.ManageAsync(c.ctx, fresh); err != nil {
			slog.Error("certificate management", "err", err)
		}
	}
}

// certStatus is shown in the panel.
type certStatus struct {
	Domain    string    `json:"domain"`
	NotBefore time.Time `json:"not_before,omitzero"`
	NotAfter  time.Time `json:"not_after,omitzero"`
	RenewAt   time.Time `json:"renew_at,omitzero"` // chosen inside the window the CA suggested
	Serial    string    `json:"serial,omitempty"`
	LastError string    `json:"last_error,omitempty"`
	ErrorAt   time.Time `json:"error_at,omitzero"`
}

func (c *certManager) status() []certStatus {
	out := []certStatus{}
	if c.static != nil {
		if l := c.static.Leaf; l != nil {
			for _, d := range l.DNSNames {
				out = append(out, certStatus{Domain: d, NotBefore: l.NotBefore, NotAfter: l.NotAfter, Serial: l.SerialNumber.Text(16)})
			}
		}
		return out
	}
	c.mu.Lock()
	domains, errs := slices.Clone(c.domains), map[string]certError{}
	for k, v := range c.errs {
		errs[k] = v
	}
	c.mu.Unlock()
	for _, d := range domains {
		s := certStatus{Domain: d, LastError: errs[d].msg, ErrorAt: errs[d].at}
		for _, cert := range c.cache.AllMatchingCertificates(d) {
			if l := cert.Leaf; l != nil && l.NotAfter.After(s.NotAfter) {
				s.NotBefore, s.NotAfter, s.Serial = l.NotBefore, l.NotAfter, l.SerialNumber.Text(16)
			}
		}
		s.RenewAt = c.renewAt(d)
		out = append(out, s)
	}
	return out
}

// renewAt reads the renewal time certmagic stored with the certificate.
func (c *certManager) renewAt(domain string) time.Time {
	ctx, cancel := context.WithTimeout(c.ctx, 2*time.Second)
	defer cancel()
	b, err := c.magic.Storage.Load(ctx, certmagic.StorageKeys.SiteMeta(c.issuer.IssuerKey(), domain))
	if err != nil {
		return time.Time{}
	}
	var meta struct {
		IssuerData struct {
			RenewalInfo struct {
				Selected time.Time `json:"_selectedTime"`
				Window   struct {
					Start time.Time `json:"start"`
				} `json:"suggestedWindow"`
			} `json:"renewal_info"`
		} `json:"issuer_data"`
	}
	if json.Unmarshal(b, &meta) != nil {
		return time.Time{}
	}
	if ri := meta.IssuerData.RenewalInfo; !ri.Selected.IsZero() {
		return ri.Selected
	}
	return meta.IssuerData.RenewalInfo.Window.Start
}

// renew replaces the certificate now, regardless of its age.
func (c *certManager) renew(ctx context.Context, domain string) error {
	c.mu.Lock()
	known := slices.Contains(c.domains, domain)
	c.mu.Unlock()
	if c.static != nil || !known {
		return errors.New("domain is not managed")
	}
	if err := c.magic.RenewCertSync(ctx, domain, true); err != nil {
		return err
	}
	// Reload it from storage, so that the next handshake uses it.
	_, err := c.magic.CacheManagedCertificate(ctx, domain)
	return err
}

func (c *certManager) close() {
	c.cancel()
	if c.cache != nil {
		c.cache.Stop()
	}
}
