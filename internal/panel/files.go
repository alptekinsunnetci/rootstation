package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/media"
)

type pgconnTag = pgconn.CommandTag

const (
	maxBackupFile  = 200 << 20
	maxBackupVideo = 500 << 20
	maxLogo        = 1 << 20
	uploadTime     = 30 * time.Minute
)

// store writes the request body to dir under a random name. Everyone can
// send one file at a time, so nobody fills the disk with unfinished ones.
func (c *call) store(dir, ext string, limit int64) (path string, size int64, head []byte, err error) {
	if _, on := c.S.uploads.LoadOrStore(c.User.ID, true); on {
		return "", 0, nil, fail(http.StatusTooManyRequests, "uploading", "another file of yours is still being sent")
	}
	defer c.S.uploads.Delete(c.User.ID)
	http.NewResponseController(c.W).SetReadDeadline(time.Now().Add(uploadTime))
	path = filepath.Join(dir, randomToken(24)+ext)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return "", 0, nil, err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(path)
		}
	}()
	body := http.MaxBytesReader(c.W, c.R.Body, limit)
	head = make([]byte, 512)
	n, err := io.ReadFull(body, head)
	head = head[:n]
	if err != nil && !errors.Is(err, io.ErrUnexpectedEOF) {
		return "", 0, nil, invalid("empty file")
	}
	size, err = io.Copy(f, io.MultiReader(bytes.NewReader(head), body))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		err = fail(http.StatusRequestEntityTooLarge, "too_large", fmt.Sprintf("the file is larger than %d MB", limit>>20))
	}
	return path, size, head, err
}

func cleanFileName(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || strings.ContainsRune(`/\`, r) {
			return -1
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 120 {
		s = string(r[:120])
	}
	if s == "" {
		s = "yedek"
	}
	return s
}

func (c *call) backupUpload() error {
	st, err := c.station(c.S.db)
	if err != nil {
		return err // before accepting a large body
	}
	limit := int64(maxBackupFile)
	if st.Kind == config.KindVideo {
		limit = maxBackupVideo
	}
	path, size, _, err := c.store(filepath.Join(c.S.cfg.MediaDir, "uploads"), "", limit)
	if err != nil {
		return err
	}
	name := cleanFileName(c.R.URL.Query().Get("name"))
	old := ""
	err = c.change("backup_file_uploaded", func(tx pgx.Tx, s *station) (any, error) {
		var err error
		if old, err = c.dropBackup(tx, s.ID); err != nil {
			return nil, err
		}
		_, err = tx.Exec(c.ctx(), `INSERT INTO backup_files (station_id, name, path, size) VALUES ($1, $2, $3, $4)`, s.ID, name, filepath.Base(path), size)
		return map[string]any{"name": name, "size": size}, err
	})
	if err != nil {
		os.Remove(path)
		return err
	}
	c.removeUpload(old)
	return c.done()
}

// dropBackup deletes the entry with its converted versions and returns the
// name of the upload, which is deleted after the transaction.
func (c *call) dropBackup(tx pgx.Tx, station string) (path string, err error) {
	err = tx.QueryRow(c.ctx(), `DELETE FROM backup_files WHERE station_id = $1 RETURNING path`, station).Scan(&path)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return path, err
}

func (c *call) removeUpload(name string) {
	if name == "" {
		return
	}
	if err := os.Remove(filepath.Join(c.S.cfg.MediaDir, "uploads", name)); err != nil {
		slog.Warn("old backup file not deleted, the cleanup tries again", "err", err)
	}
}

func (c *call) backupDelete() error {
	old := ""
	err := c.change("backup_file_deleted", func(tx pgx.Tx, s *station) (any, error) {
		var err error
		old, err = c.dropBackup(tx, s.ID)
		return nil, err
	})
	if err != nil {
		return err
	}
	c.removeUpload(old)
	return c.done()
}

func (c *call) logoUpload() error {
	if _, err := c.station(c.S.db); err != nil {
		return err
	}
	dir := filepath.Join(c.S.cfg.MediaDir, "fallback", "logos") // the engine serves it from there
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	path, _, head, err := c.store(dir, ".img", maxLogo)
	if err != nil {
		return err
	}
	if t := http.DetectContentType(head); t != "image/png" && t != "image/jpeg" && t != "image/webp" {
		os.Remove(path)
		return fail(http.StatusUnsupportedMediaType, "image_type", "use a PNG, JPEG or WebP image")
	}
	err = c.change("logo_uploaded", func(tx pgx.Tx, s *station) (any, error) {
		_, err := tx.Exec(c.ctx(), `UPDATE stations SET logo = $2 WHERE id = $1`, s.ID, "logos/"+filepath.Base(path))
		return nil, err
	})
	if err != nil {
		os.Remove(path)
		return err
	}
	return c.done()
}

func (c *call) logoDelete() error {
	err := c.change("logo_deleted", func(tx pgx.Tx, s *station) (any, error) {
		_, err := tx.Exec(c.ctx(), `UPDATE stations SET logo = '' WHERE id = $1`, s.ID)
		return nil, err
	})
	if err != nil {
		return err
	}
	return c.done()
}

// filesLoop converts backup files to the format each mount needs and removes
// files nothing refers to any more.
func (s *Server) filesLoop(ctx context.Context) {
	// Videos take minutes. The files of radio stations must not wait for them.
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { s.convertVideos(ctx) })
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if err := s.convertMissing(ctx, false); err != nil && ctx.Err() == nil {
			slog.Error("backup file conversion", "err", err)
		}
		if err := s.sweepFiles(ctx); err != nil && ctx.Err() == nil {
			slog.Error("file cleanup", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.filesNow:
			poke(s.videosNow)
		}
	}
}

func (s *Server) convertVideos(ctx context.Context) {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for {
		if err := s.convertMissing(ctx, true); err != nil && ctx.Err() == nil {
			slog.Error("backup video conversion", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.videosNow:
		}
	}
}

func (s *Server) convertMissing(ctx context.Context, video bool) error {
	list, err := loadStations(ctx, s.db, nil)
	if err != nil {
		return err
	}
	for _, st := range list {
		if (st.Kind == config.KindVideo) != video {
			continue
		}
		if err := s.dropVariants(ctx, st); err != nil {
			return err
		}
		mounts := st.Mounts
		if st.Kind == config.KindVideo { // it has none, but needs one version of the file
			mounts = []stationMount{{UseFile: st.backupVideo() == nil, codec: media.CodecVideo}}
		}
		for i := range mounts {
			m := &mounts[i]
			if st.Backup == nil || !m.UseFile || st.variant(m) != nil || !s.mayConvert(st.ID, st.Backup.path) {
				continue
			}
			ext := "." + m.codec
			job := media.Job{Source: st.Backup.path, Target: st.ID + "-" + randomToken(12) + ext, Codec: m.codec, SampleRate: m.sampleRate, Channels: m.channels, Bitrate: m.bitrate}
			res, err := s.convert(ctx, job)
			if err != nil {
				return err // media container not reachable, try again later
			}
			done := st.ID + "/" + st.Backup.path
			s.conversionsMu.Lock()
			s.conversions[done] = append(s.conversions[done], time.Now())
			s.conversionsMu.Unlock()
			v := backupVariant{Codec: m.codec, SampleRate: m.sampleRate, Channels: m.channels, Bitrate: m.bitrate, Status: "ready", Seconds: float32(res.Seconds), path: job.Target}
			if res.Error != "" {
				v.Status, v.Error, v.path = "error", res.Error, ""
				slog.Warn("backup file not usable", "station", st.ID, "err", res.Error)
			}
			// The file may have been replaced while it was converted.
			if _, err := s.db.Exec(ctx, `INSERT INTO backup_variants (station_id, codec, sample_rate, channels, bitrate_kbps, path, status, error, seconds)
				SELECT station_id, $3, $4, $5, $6, $7, $8, $9, $10 FROM backup_files WHERE station_id = $1 AND path = $2 ON CONFLICT DO NOTHING`,
				st.ID, st.Backup.path, v.Codec, v.SampleRate, v.Channels, v.Bitrate, v.path, v.Status, v.Error, v.Seconds); err != nil {
				return err
			}
			st.Backup.Variants = append(st.Backup.Variants, v)
			s.changed()
		}
	}
	return nil
}

// spareVariants stay for encoders that change between formats.
const spareVariants = 2

// dropVariants forgets converted files that no mount uses. An encoder can
// announce many formats one after another, and each file takes space.
func (s *Server) dropVariants(ctx context.Context, st *station) error {
	if st.Backup == nil {
		return nil
	}
	inUse := map[*backupVariant]bool{}
	inUse[st.backupVideo()] = true
	for i := range st.Mounts {
		inUse[st.variant(&st.Mounts[i])] = true
	}
	var spare []backupVariant
	for i := range st.Backup.Variants {
		if v := &st.Backup.Variants[i]; !inUse[v] {
			spare = append(spare, *v)
		}
	}
	slices.SortFunc(spare, func(a, b backupVariant) int { return b.made.Compare(a.made) })
	for _, v := range spare[min(len(spare), spareVariants):] {
		if _, err := s.db.Exec(ctx, `DELETE FROM backup_variants WHERE station_id = $1 AND codec = $2 AND sample_rate = $3 AND channels = $4`, st.ID, v.Codec, v.SampleRate, v.Channels); err != nil {
			return err
		}
	}
	return nil
}

// mayConvert allows a station eight conversions of one upload in an hour.
func (s *Server) mayConvert(station, upload string) bool {
	s.conversionsMu.Lock()
	defer s.conversionsMu.Unlock()
	for k, v := range s.conversions {
		if v = slices.DeleteFunc(v, func(t time.Time) bool { return time.Since(t) > time.Hour }); len(v) == 0 {
			delete(s.conversions, k)
		} else {
			s.conversions[k] = v
		}
	}
	return len(s.conversions[station+"/"+upload]) < 8
}

func (s *Server) convert(ctx context.Context, j media.Job) (res media.Result, err error) {
	b, _ := json.Marshal(j)
	ctx, cancel := context.WithTimeout(ctx, 12*time.Minute)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", s.cfg.MediaURL+"/convert", bytes.NewReader(b))
	if err != nil {
		return res, err
	}
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return res, err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return res, fmt.Errorf("media service: %s", r.Status)
	}
	return res, json.NewDecoder(r.Body).Decode(&res)
}

func (s *Server) sweepFiles(ctx context.Context) error {
	used := map[string]bool{}
	rows, err := s.db.Query(ctx, `SELECT 'uploads/' || path FROM backup_files UNION ALL SELECT 'fallback/' || path FROM backup_variants WHERE path <> ''
		UNION ALL SELECT 'fallback/' || logo FROM stations WHERE logo <> ''`)
	if err != nil {
		return err
	}
	var p string
	if _, err := pgx.ForEachRow(rows, []any{&p}, func() error { used[p] = true; return nil }); err != nil {
		return err
	}
	for _, d := range []string{"uploads", "fallback", "fallback/logos"} {
		files, err := os.ReadDir(filepath.Join(s.cfg.MediaDir, d))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, f := range files {
			i, err := f.Info()
			// Young files may belong to a request that is still running, or be on air.
			if err != nil || f.IsDir() || used[d+"/"+f.Name()] || time.Since(i.ModTime()) < 30*time.Minute {
				continue
			}
			if err := os.Remove(filepath.Join(s.cfg.MediaDir, d, f.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}
