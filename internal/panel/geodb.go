package panel

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"

	"rootstation.com/broadcast-server/internal/geo"
)

// MaxMind's license requires old versions to be destroyed within 30 days.
const geoMaxAge = 30 * 24 * time.Hour

// geoLoop looks for new databases once a day and after a settings change.
func (s *Server) geoLoop(ctx context.Context) {
	t := time.NewTicker(24 * time.Hour)
	defer t.Stop()
	for {
		err := s.updateGeo(ctx)
		if err != nil && ctx.Err() == nil {
			slog.Error("location databases", "err", err)
		}
		setErr(&s.geoErr, err)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.geoNow:
		}
	}
}

func (s *Server) geoDir() string { return filepath.Join(s.cfg.MediaDir, "geo") }

func (s *Server) updateGeo(ctx context.Context) error {
	set, err := s.settings(ctx)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.geoDir(), 0o750); err != nil {
		return err
	}
	key, err := s.box.open(set.Geo.LicenseKey)
	if err != nil {
		return err
	}
	var errs []error
	for _, file := range []string{geo.CityFile, geo.ASNFile} {
		path := filepath.Join(s.geoDir(), file)
		if set.Geo.AccountID != "" && key != "" {
			err = s.downloadGeo(ctx, set.Geo.AccountID, key, strings.TrimSuffix(file, ".mmdb"), path)
			errs = append(errs, err)
		}
		if st, serr := os.Stat(path); serr == nil && time.Since(st.ModTime()) > geoMaxAge {
			errs = append(errs, os.Remove(path))
		}
	}
	return errors.Join(errs...)
}

func (s *Server) geoRequest(ctx context.Context, method, account, key, edition, suffix string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, method, s.cfg.GeoURL+"/geoip/databases/"+edition+"/download?suffix="+suffix, nil)
	if err != nil {
		return nil, err
	}
	req.SetBasicAuth(account, key) // net/http drops it when redirected to another host
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("MaxMind is not reachable: %w", err)
	}
	if r.StatusCode != http.StatusOK {
		r.Body.Close()
		if r.StatusCode == http.StatusUnauthorized {
			return nil, errors.New("MaxMind refused the account number or license key")
		}
		return nil, fmt.Errorf("MaxMind answered %s", r.Status)
	}
	return r, nil
}

// downloadGeo replaces path when a newer version exists. The old version is
// gone with the rename.
func (s *Server) downloadGeo(ctx context.Context, account, key, edition, path string) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	// A HEAD request does not count against the daily download limit.
	h, err := s.geoRequest(ctx, "HEAD", account, key, edition, "tar.gz")
	if err != nil {
		return err
	}
	h.Body.Close()
	modified, _ := http.ParseTime(h.Header.Get("Last-Modified"))
	if st, err := os.Stat(path); err == nil && !modified.IsZero() && !modified.After(st.ModTime()) {
		return nil
	}
	r, err := s.geoRequest(ctx, "GET", account, key, edition, "tar.gz.sha256")
	if err != nil {
		return err
	}
	sum, err := io.ReadAll(io.LimitReader(r.Body, 1024))
	r.Body.Close()
	if err != nil {
		return err
	}
	if r, err = s.geoRequest(ctx, "GET", account, key, edition, "tar.gz"); err != nil {
		return err
	}
	defer r.Body.Close()
	hash := sha256.New()
	body := io.TeeReader(io.LimitReader(r.Body, 1<<30), hash)
	gz, err := gzip.NewReader(body)
	if err != nil {
		return err
	}
	tmp := path + ".new"
	defer os.Remove(tmp)
	found := false
	for tr := tar.NewReader(gz); ; {
		e, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if found || e.Typeflag != tar.TypeReg || !strings.HasSuffix(e.Name, "/"+edition+".mmdb") {
			continue
		}
		f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o640)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, io.LimitReader(tr, 1<<30))
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		found = true
	}
	if _, err := io.Copy(io.Discard, body); err != nil { // complete the hash
		return err
	}
	want, _, _ := strings.Cut(string(sum), " ")
	if !found || hex.EncodeToString(hash.Sum(nil)) != strings.TrimSpace(want) {
		return fmt.Errorf("%s: download is damaged", edition)
	}
	db, err := maxminddb.Open(tmp)
	if err != nil {
		return fmt.Errorf("%s: %w", edition, err)
	}
	db.Close()
	if err := os.Rename(tmp, path); err != nil {
		return err
	}
	slog.Info("location database updated", "edition", edition)
	return nil
}
