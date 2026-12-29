package panel

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// Replacing the engine cuts off listeners for a moment, so an administrator
// chooses the time. The panel has no access to Docker: update.sh waits on the
// host, asks for the chosen time and does the work.

type engineUpdate struct {
	Version string     `json:"version"`
	At      *time.Time `json:"at"`
	Waiting bool       `json:"waiting"` // update.sh is still running
}

const updateAsks = 30 * time.Second // see update.sh

func (s *Server) engineUpdate(ctx context.Context) (*engineUpdate, error) {
	var u engineUpdate
	var asked time.Time
	err := s.db.QueryRow(ctx, `SELECT version, at, asked_at FROM engine_update`).Scan(&u.Version, &u.At, &asked)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	u.Waiting = time.Since(asked) < 4*updateAsks
	return &u, err
}

func (c *call) engineUpdatePut() error {
	var in struct {
		At  *time.Time `json:"at"`  // null: not yet
		Now bool       `json:"now"` // does not depend on the clock of the browser
	}
	if err := c.read(&in); err != nil {
		return err
	}
	if in.Now {
		now := time.Now()
		in.At = &now
	} else if in.At != nil && (time.Until(*in.At) > 31*24*time.Hour || time.Since(*in.At) > time.Minute) {
		return invalid("choose a time within one month from now")
	}
	err := c.tx(func(tx pgx.Tx) error {
		t, err := tx.Exec(c.ctx(), `UPDATE engine_update SET at = $1`, in.At)
		if err != nil {
			return err
		}
		if t.RowsAffected() == 0 {
			return errNotFound
		}
		return c.audit(tx, "engine_update_scheduled", "", in)
	})
	if err != nil {
		return err
	}
	return c.done()
}

// EngineUpdate is the side of update.sh. "due" answers due, wait or none.
func EngineUpdate(ctx context.Context, databaseURL string, args []string) (answer string, err error) {
	db, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return "", err
	}
	defer db.Close(ctx)
	switch {
	case len(args) == 2 && args[0] == "offer":
		_, err = db.Exec(ctx, `INSERT INTO engine_update (version) VALUES ($1) ON CONFLICT (one) DO UPDATE SET version = excluded.version, at = NULL, asked_at = now()`, args[1])
	case len(args) == 1 && args[0] == "due":
		err = db.QueryRow(ctx, `UPDATE engine_update SET asked_at = now() RETURNING CASE WHEN at <= now() THEN 'due' ELSE 'wait' END`).Scan(&answer)
		if errors.Is(err, pgx.ErrNoRows) { // install.sh has replaced the engine meanwhile
			return "none", nil
		}
	case len(args) == 1 && args[0] == "done":
		_, err = db.Exec(ctx, `DELETE FROM engine_update`)
	default:
		err = fmt.Errorf("usage: panel engine-update offer VERSION | due | done")
	}
	return answer, err
}

// ResetPassword gives an account a new password and removes its second factor
// and all sessions and API keys.
// It is for administrators who can sign in on the host but not in the panel.
func ResetPassword(ctx context.Context, databaseURL, email string) (password string, err error) {
	password = randomToken(20)
	h, err := hashNew(password)
	if err != nil {
		return "", err
	}
	db, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		return "", err
	}
	defer db.Close(ctx)
	return password, pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		var id int64
		err := tx.QueryRow(ctx, `UPDATE users SET password_hash = $2, totp_enabled = false, totp_secret = '', recovery_codes = '{}', totp_last_step = 0
			WHERE lower(email) = lower($1) RETURNING id`, email, h).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("there is no account %q", email)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `DELETE FROM sessions WHERE user_id = $1`, id)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `DELETE FROM api_keys WHERE user_id = $1`, id)
		}
		if err == nil {
			_, err = tx.Exec(ctx, `INSERT INTO audit_log (actor, action, target, detail) VALUES ('host', 'password_reset', $1, '{}')`, email)
		}
		return err
	})
}
