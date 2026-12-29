package backup

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"filippo.io/age"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// StatsLock is the advisory lock that the panel holds, shared, while it
// changes the statistics in both databases.
const StatsLock = 727276

// Config of the service.
type Config struct {
	Dir     string // where the files are kept
	Sources Sources
	KeyFile string        // belongs to the service alone
	Poll    time.Duration // how often it looks for work; 0: 5 s
}

type Service struct {
	Config
	db  *pgxpool.Pool
	key *age.X25519Identity
}

// Beat is what the service reports about itself.
type Beat struct {
	Free      int64  `json:"free_bytes"` // -1: unknown
	Recipient string `json:"recipient"`  // for Seal
}

const (
	timeLimit  = 6 * time.Hour
	tries      = 3
	tryAgain   = 30 * time.Minute
	keepFailed = 30 * day
)

// Run works until ctx ends.
func Run(ctx context.Context, c Config) error {
	db, err := pgxpool.New(ctx, c.Sources.DatabaseURL)
	if err != nil {
		return errors.New("DATABASE_URL is not valid")
	}
	defer db.Close()
	key, err := openKey(c.KeyFile)
	if err != nil {
		return fmt.Errorf("key of the service: %w", err)
	}
	s := &Service{c, db, key}
	last := ""
	for begun := false; ; {
		if !begun {
			err = s.cleanUp(ctx)
			begun = err == nil
		}
		if begun {
			err = s.step(ctx)
		}
		if ctx.Err() != nil {
			return nil
		}
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if msg != last && msg != "" { // e.g. the panel has not made the tables yet
			slog.Warn("backup service", "err", err)
		}
		last = msg
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(cmp.Or(c.Poll, 5*time.Second)):
		}
	}
}

// cleanUp removes what an interrupted run has left.
func (s *Service) cleanUp(ctx context.Context) error {
	left, err := filepath.Glob(filepath.Join(s.Dir, ".tmp-*"))
	if err != nil {
		return err
	}
	for _, d := range left {
		if err := os.RemoveAll(d); err != nil {
			return err
		}
	}
	_, err = s.db.Exec(ctx, `UPDATE system_backups SET state = CASE WHEN stored THEN 'ready' ELSE 'failed' END, error = CASE WHEN stored THEN '' ELSE 'interrupted' END,
		remote = CASE WHEN stored THEN 'failed' ELSE '' END, remote_error = CASE WHEN stored THEN 'interrupted' ELSE '' END, step = '', finished_at = now() WHERE state = 'running'`)
	return err
}

// adopt lists files that the database does not know: a run was interrupted at
// a bad moment, the disk was away for a while, or the database is an older one.
func (s *Service) adopt(ctx context.Context, list []row) error {
	files, err := os.ReadDir(s.Dir)
	if err != nil {
		return err
	}
	known := map[string]bool{}
	for _, r := range list {
		known[r.Name] = r.Stored || r.Remove || r.State == "running" || r.State == "waiting"
	}
	for _, f := range files {
		name, ok := strings.CutSuffix(f.Name(), Suffix)
		if !ok || known[name] || !nameRE.MatchString(name) {
			continue
		}
		i, err := f.Info()
		if err != nil {
			continue
		}
		slog.Info("backup file found", "backup", name)
		if _, err := s.db.Exec(ctx, `INSERT INTO system_backups (name, state, created_at, finished_at, size, stored) VALUES ($1, 'ready', $2, $2, $3, true)
			ON CONFLICT (name) DO UPDATE SET state = 'ready', error = '', size = excluded.size, stored = true`, name, i.ModTime(), i.Size()); err != nil {
			return err
		}
	}
	return nil
}

type row struct {
	ID        int64
	Name      string
	Scheduled bool
	State     string
	Created   time.Time
	Stored    bool
	Remote    string
	Remove    bool
}

func (s *Service) rows(ctx context.Context) ([]row, error) {
	r, err := s.db.Query(ctx, `SELECT id, name, scheduled, state, created_at, stored, remote, remove FROM system_backups ORDER BY created_at DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(r, pgx.RowToStructByPos[row])
}

func (s *Service) settings(ctx context.Context) (set Settings, loc *time.Location, err error) {
	set, loc = Defaults(), time.UTC
	rows, err := s.db.Query(ctx, `SELECT key, value::text FROM settings WHERE key IN ('backup', 'general')`)
	if err != nil {
		return set, loc, err
	}
	var k, v string
	_, err = pgx.ForEachRow(rows, []any{&k, &v}, func() error {
		if k == "backup" {
			return json.Unmarshal([]byte(v), &set)
		}
		var g struct {
			Timezone string `json:"timezone"`
		}
		if err := json.Unmarshal([]byte(v), &g); err != nil {
			return err
		}
		if l, err := time.LoadLocation(g.Timezone); err == nil {
			loc = l
		}
		return nil
	})
	if err == nil {
		err = set.Validate()
	}
	return set, loc, err
}

func (s *Service) step(ctx context.Context) error {
	set, loc, err := s.settings(ctx)
	if err != nil {
		return err
	}
	list, err := s.rows(ctx)
	if err != nil {
		return err
	}
	beat, _ := json.Marshal(Beat{Free: free(s.Dir), Recipient: s.key.Recipient().String()})
	if _, err := s.db.Exec(ctx, `INSERT INTO job_results (job, ok, detail) VALUES ('backup_service', true, $1)
		ON CONFLICT (job) DO UPDATE SET at = now(), ok = true, detail = excluded.detail`, string(beat)); err != nil {
		return err
	}
	if err := s.adopt(ctx, list); err != nil {
		return err
	}
	if list, err = s.rows(ctx); err != nil { // with what was just adopted, or expire would undo it
		return err
	}
	if err := s.expire(ctx, &set, list); err != nil {
		return err
	}
	for i := len(list) - 1; i >= 0; i-- { // the oldest wish first
		if r := list[i]; r.State == "waiting" && !r.Remove {
			return s.run(ctx, &set, r)
		}
	}
	if now := time.Now(); due(&set, loc, list, now) {
		_, err = s.db.Exec(ctx, `INSERT INTO system_backups (name, scheduled) VALUES ($1, true) ON CONFLICT DO NOTHING`, Name(now.In(loc)))
	}
	return err
}

// Name of a backup that is made at t.
func Name(t time.Time) string { return "rootstation-" + t.Format("20060102-150405") }

// due reports whether the schedule asks for a backup. One that was missed,
// because the server was off, is made as soon as possible.
func due(set *Settings, loc *time.Location, list []row, now time.Time) bool {
	if !set.Enabled {
		return false
	}
	slot := set.last(now, loc)
	failed := 0
	for _, r := range list {
		if r.Created.Before(slot) {
			break
		}
		if !r.Scheduled {
			continue
		}
		if r.State != "failed" || now.Sub(r.Created) < tryAgain {
			return false
		}
		failed++
	}
	return failed < tries
}

func (s *Service) run(ctx context.Context, set *Settings, r row) error {
	log := slog.With("backup", r.Name)
	step := func(v string) {
		if _, err := s.db.Exec(ctx, `UPDATE system_backups SET state = 'running', step = $2 WHERE id = $1`, r.ID, v); err != nil {
			log.Warn("backup progress not saved", "err", err)
		}
	}
	step("databases")
	log.Info("backup started")
	c, cancel := context.WithTimeout(ctx, timeLimit)
	defer cancel()
	size, err := s.make(c, set, r.Name, step)
	if ctx.Err() != nil {
		return ctx.Err() // marked as interrupted at the next start
	}
	if err != nil {
		log.Error("backup failed", "err", err)
		return s.save(ctx, `UPDATE system_backups SET state = 'failed', step = '', error = $2, finished_at = now() WHERE id = $1`, r.ID, short(err))
	}
	// From here on the file is listed, even if something goes wrong while it is sent.
	if err := s.save(ctx, `UPDATE system_backups SET stored = true, size = $2 WHERE id = $1`, r.ID, size); err != nil {
		return err
	}
	remote, remoteErr := "", ""
	if set.Remote.Enabled {
		step("sending")
		remote = "stored"
		if err := s.send(c, set, r.Name); err != nil {
			log.Error("backup not sent to the storage", "err", err)
			remote, remoteErr = "failed", short(err)
		}
	}
	log.Info("backup finished", "bytes", size, "remote", remote)
	return s.save(ctx, `UPDATE system_backups SET state = 'ready', step = '', remote = $2, remote_error = $3, finished_at = now() WHERE id = $1`, r.ID, remote, remoteErr)
}

// save writes the result of a run. A backup can take hours, so it waits for a
// database that is away for a moment.
func (s *Service) save(ctx context.Context, sql string, args ...any) error {
	for {
		_, err := s.db.Exec(ctx, sql, args...)
		if err == nil || ctx.Err() != nil {
			return err
		}
		slog.Warn("backup result not saved, trying again", "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}
}

func short(err error) string {
	return strings.ToValidUTF8(err.Error()[:min(len(err.Error()), 500)], "")
}

var nameRE = regexp.MustCompile(`^rootstation-[0-9]{8}-[0-9]{6}$`)

func (s *Service) make(ctx context.Context, set *Settings, name string, step func(string)) (int64, error) {
	if !nameRE.MatchString(name) {
		return 0, errors.New("invalid name")
	}
	if set.Passphrase == "" {
		return 0, errors.New("choose a passphrase for the backups first")
	}
	pass, err := s.open(set.Passphrase)
	if err != nil {
		return 0, err
	}
	// The parts exist twice until the encrypted file is finished.
	if have, need := free(s.Dir), 2*(s.Sources.used()+s.databases(ctx))+2*reserve; have >= 0 && have < need {
		return 0, fmt.Errorf("not enough disk space: %d MB free, %d MB needed", have>>20, need>>20)
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go func() { // the databases and the engine may write to the same disk
		for t := time.Tick(time.Second); ; {
			select {
			case <-ctx.Done():
				return
			case <-t:
				if have := free(s.Dir); have >= 0 && have < reserve {
					cancel(errDiskFull)
				}
			}
		}
	}()
	size, err := s.Sources.create(ctx, s.Dir, name, pass, step, func(f func() error) error {
		conn, err := pgx.Connect(ctx, s.Sources.DatabaseURL)
		if err != nil {
			return errors.New("PostgreSQL does not answer")
		}
		defer conn.Close(context.WithoutCancel(ctx)) // releases the lock
		wait, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		if _, err := conn.Exec(wait, `SELECT pg_advisory_lock($1)`, StatsLock); err != nil {
			return errors.New("the panel is busy with the statistics")
		}
		return f()
	})
	if err != nil && context.Cause(ctx) == errDiskFull {
		err = errDiskFull
	}
	return size, err
}

// reserve is the space that a backup leaves free.
const reserve = 200 << 20

var errDiskFull = errors.New("the disk became too full, the backup was stopped")

// databases is about the size of what the two databases will write.
func (s *Service) databases(ctx context.Context) int64 {
	var pg int64
	if err := s.db.QueryRow(ctx, `SELECT pg_database_size(current_database())`).Scan(&pg); err != nil {
		slog.Warn("size of the database", "err", err)
	}
	return pg + s.Sources.statistics(ctx)
}

func (s *Service) bucket(set *Settings) (*bucket, error) {
	secret, err := s.open(set.Remote.SecretKey)
	if err != nil {
		return nil, err
	}
	return newBucket(set.Remote, secret), nil
}

func (s *Service) send(ctx context.Context, set *Settings, name string) error {
	b, err := s.bucket(set)
	if err != nil {
		return err
	}
	return b.upload(ctx, name+Suffix, filepath.Join(s.Dir, name+Suffix))
}

// expire deletes what is no longer wanted. Backups that failed do not count,
// so good ones are never replaced by nothing.
func (s *Service) expire(ctx context.Context, set *Settings, list []row) error {
	// Those made by hand are counted separately: they must not push out the scheduled ones.
	var locals, remotes [2]int
	for _, r := range list {
		if r.State == "running" || r.State == "waiting" && !r.Remove {
			continue
		}
		kind := 0
		if r.Scheduled {
			kind = 1
		}
		if r.Stored {
			locals[kind]++
		}
		if r.Remote == "stored" {
			remotes[kind]++
		}
		file := filepath.Join(s.Dir, r.Name+Suffix)
		if r.Stored && nameRE.MatchString(r.Name) && (r.Remove || locals[kind] > set.Keep) {
			if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
			slog.Info("backup deleted", "backup", r.Name)
			r.Stored = false
		} else if _, err := os.Stat(file); r.Stored && errors.Is(err, os.ErrNotExist) {
			r.Stored = false // e.g. after a restore on another server
		}
		if r.Remote == "stored" && set.Remote.Enabled && nameRE.MatchString(r.Name) && (r.Remove || remotes[kind] > set.Remote.Keep) {
			b, err := s.bucket(set)
			if err == nil {
				err = b.delete(ctx, r.Name+Suffix)
			}
			if err != nil {
				slog.Warn("old backup not deleted from the storage", "backup", r.Name, "err", err)
				if _, err := s.db.Exec(ctx, `UPDATE system_backups SET stored = $2, remove = false, remote_error = $3 WHERE id = $1`, r.ID, r.Stored, short(err)); err != nil {
					return err
				}
				continue
			}
			r.Remote = ""
		}
		gone := !r.Stored && r.Remote != "stored"
		var err error
		switch {
		case r.State == "deleted" && time.Since(r.Created) < 8*day:
		case gone && r.Scheduled && (r.Remove || r.State == "ready"):
			// The schedule must still know about it, or it would make a new one at once.
			_, err = s.db.Exec(ctx, `UPDATE system_backups SET state = 'deleted', stored = false, remote = '', remove = false WHERE id = $1`, r.ID)
		case gone && (r.State == "deleted" || r.Remove || r.State == "ready" || time.Since(r.Created) > keepFailed):
			_, err = s.db.Exec(ctx, `DELETE FROM system_backups WHERE id = $1`, r.ID)
		default:
			_, err = s.db.Exec(ctx, `UPDATE system_backups SET stored = $2, remote = $3 WHERE id = $1 AND (stored, remote) IS DISTINCT FROM ($2, $3)`, r.ID, r.Stored, r.Remote)
		}
		if err != nil {
			return err
		}
	}
	return nil
}
