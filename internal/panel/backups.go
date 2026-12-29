package panel

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"rootstation.com/broadcast-server/internal/backup"
)

// Backups are made by a service of their own, see internal/backup. The panel
// only writes wishes into the database and hands out the encrypted files.

type systemBackup struct {
	ID          int64      `json:"id"`
	Name        string     `json:"name"`
	Scheduled   bool       `json:"scheduled"`
	State       string     `json:"state"`
	Step        string     `json:"step"`
	Created     time.Time  `json:"created_at"`
	Finished    *time.Time `json:"finished_at"`
	Size        int64      `json:"size"`
	Error       string     `json:"error"`
	Stored      bool       `json:"stored"`
	Remote      string     `json:"remote"`
	RemoteError string     `json:"remote_error"`
	Remove      bool       `json:"remove"`
}

const systemBackupColumns = `id, name, scheduled, state, step, created_at, finished_at, size, error, stored, remote, remote_error, remove`

func (c *call) backupList() error {
	rows, err := c.S.db.Query(c.ctx(), `SELECT `+systemBackupColumns+` FROM system_backups WHERE state <> 'deleted' ORDER BY created_at DESC, id DESC LIMIT 500`)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[systemBackup])
	if err != nil {
		return err
	}
	set, err := c.S.settings(c.ctx())
	if err != nil {
		return err
	}
	out := map[string]any{"backups": append([]systemBackup{}, list...), "ready": set.Backup.Passphrase != "", "free_bytes": -1}
	var at time.Time
	var detail string
	if err := c.S.db.QueryRow(c.ctx(), `SELECT at, detail FROM job_results WHERE job = 'backup_service'`).Scan(&at, &detail); err == nil {
		var b backup.Beat
		if json.Unmarshal([]byte(detail), &b) == nil {
			out["free_bytes"] = b.Free
		}
	}
	working := len(list) > 0 && list[0].State == "running" // it says nothing while it works
	out["service_online"] = time.Since(at) < time.Minute || working && time.Since(at) < 7*time.Hour
	if set.Backup.Enabled {
		if loc, err := time.LoadLocation(set.General.Timezone); err == nil {
			out["next_at"] = set.Backup.Next(time.Now(), loc)
		}
	}
	return c.json(out)
}

// backupKey is the public key of the backup service.
func (s *Server) backupKey(ctx context.Context) (string, error) {
	var detail string
	var b backup.Beat
	err := s.db.QueryRow(ctx, `SELECT detail FROM job_results WHERE job = 'backup_service'`).Scan(&detail)
	if err == nil {
		err = json.Unmarshal([]byte(detail), &b)
	}
	if errors.Is(err, pgx.ErrNoRows) || err == nil && b.Recipient == "" {
		return "", fail(http.StatusConflict, "no_backup_service", "the backup service has not started yet")
	}
	return b.Recipient, err
}

func (c *call) backupNow() error {
	set, err := c.S.settings(c.ctx())
	if err != nil {
		return err
	}
	if set.Backup.Passphrase == "" {
		return fail(http.StatusConflict, "no_passphrase", "choose a passphrase for the backups first")
	}
	loc, err := time.LoadLocation(set.General.Timezone)
	if err != nil {
		loc = time.UTC
	}
	err = c.tx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(c.ctx(), `SELECT pg_advisory_xact_lock(727277)`); err != nil {
			return err
		}
		var busy bool
		if err := tx.QueryRow(c.ctx(), `SELECT EXISTS (SELECT 1 FROM system_backups WHERE state IN ('waiting', 'running'))`).Scan(&busy); err != nil {
			return err
		} else if busy {
			return fail(http.StatusConflict, "backup_running", "a backup is already being made")
		}
		name := backup.Name(time.Now().In(loc))
		if _, err := tx.Exec(c.ctx(), `INSERT INTO system_backups (name) VALUES ($1)`, name); err != nil {
			return err
		}
		return c.audit(tx, "backup_requested", name, nil)
	})
	if err != nil {
		return err
	}
	return c.done()
}

func (c *call) backupRemove() error {
	id, err := c.pathID()
	if err != nil {
		return err
	}
	var in struct {
		Password string `json:"password"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	if err := c.confirmPassword(in.Password); err != nil {
		return err
	}
	err = c.tx(func(tx pgx.Tx) error {
		var name string
		if err := tx.QueryRow(c.ctx(), `UPDATE system_backups SET remove = true WHERE id = $1 AND state NOT IN ('running', 'deleted') RETURNING name`, id).Scan(&name); err != nil {
			return err
		}
		return c.audit(tx, "backup_deleted", name, nil)
	})
	if err != nil {
		return err
	}
	return c.done()
}

// tickets let the browser fetch a large file by itself. Each is valid for one
// user and a short time, in which a broken download can continue.
type tickets struct {
	mu   sync.Mutex
	byID map[string]ticket
}

type ticket struct {
	user  int64
	file  string
	until time.Time
}

const ticketTime = 2 * time.Hour

func (t *tickets) issue(user int64, file string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	for k, v := range t.byID {
		if time.Now().After(v.until) {
			delete(t.byID, k)
		}
	}
	if t.byID == nil {
		t.byID = map[string]ticket{}
	}
	id := randomToken(32)
	t.byID[id] = ticket{user, file, time.Now().Add(ticketTime)}
	return id
}

func (c *call) backupTicket() error {
	id, err := c.pathID()
	if err != nil {
		return err
	}
	var in struct {
		Password string `json:"password"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	if err := c.confirmPassword(in.Password); err != nil {
		return err
	}
	var name string
	if err := c.S.db.QueryRow(c.ctx(), `SELECT name FROM system_backups WHERE id = $1 AND state = 'ready' AND stored AND NOT remove`, id).Scan(&name); err != nil {
		return err
	}
	if err := c.audit(c.S.db, "backup_downloaded", name, nil); err != nil {
		return err
	}
	return c.json(map[string]string{"ticket": c.S.tickets.issue(c.User.ID, name+backup.Suffix)})
}

func (c *call) backupDownload() error {
	c.S.tickets.mu.Lock()
	t, ok := c.S.tickets.byID[c.R.PathValue("ticket")]
	c.S.tickets.mu.Unlock()
	if !ok || t.user != c.User.ID || time.Now().After(t.until) {
		return errNotFound
	}
	f, err := os.Open(filepath.Join(c.S.cfg.BackupDir, filepath.Base(t.file)))
	if err != nil {
		return errNotFound
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	h := c.W.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", `attachment; filename="`+t.file+`"`)
	h.Set("Cache-Control", "no-store")
	http.ServeContent(c.W, c.R, "", st.ModTime(), f)
	return nil
}
