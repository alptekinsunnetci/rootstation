package panel

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/rtmp"
)

// Video stations can take SRT, and send their stream on to other platforms.
// Both need secrets that must be readable again; they are sealed in the
// database and never shown to anybody after they were entered or made.

const maxTargets = 5

type videoTarget struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled bool   `json:"enabled"`

	secret string
}

// loadTargets adds the platforms to the stations.
func loadTargets(ctx context.Context, q querier, ids []string, byID map[string]*station) error {
	rows, err := q.Query(ctx, `SELECT station_id, id, name, url, enabled, secret FROM video_targets WHERE $1::text[] IS NULL OR station_id = ANY ($1) ORDER BY created_at, id`, ids)
	if err != nil {
		return err
	}
	var sid string
	var t videoTarget
	_, err = pgx.ForEachRow(rows, []any{&sid, &t.ID, &t.Name, &t.URL, &t.Enabled, &t.secret}, func() error {
		if s := byID[sid]; s != nil {
			s.Targets = append(s.Targets, t)
		}
		return nil
	})
	return err
}

// videoSecrets puts into v what the video service needs in plain text.
func (s *Server) videoSecrets(st *station, v *config.Video) {
	open := func(sealed string) string {
		p, err := s.box.open(sealed)
		if err != nil { // the key file belongs to another installation
			slog.Error("a secret of the station cannot be read; it has to be entered again", "station", st.ID, "err", err)
		}
		return p
	}
	v.SRTPassphrase = open(st.srtSecret)
	for _, t := range st.Targets {
		if key := open(t.secret); t.Enabled && key != "" {
			v.Targets = append(v.Targets, config.VideoTarget{ID: t.ID, URL: t.URL, Key: key})
		}
	}
}

// changeVideo is change for settings that only a video station has.
func (c *call) changeVideo(action string, f func(tx pgx.Tx, s *station) (any, error)) error {
	return c.change(action, func(tx pgx.Tx, s *station) (any, error) {
		if s.Kind != config.KindVideo {
			return nil, errNotFound
		}
		return f(tx, s)
	})
}

// srtCreate makes a new passphrase. The old one stops working.
func (c *call) srtCreate() error {
	pass := randomToken(26)
	err := c.changeVideo("srt_created", func(tx pgx.Tx, s *station) (any, error) {
		_, err := tx.Exec(c.ctx(), `UPDATE stations SET srt_secret = $2 WHERE id = $1`, s.ID, c.S.box.seal(pass))
		return nil, err
	})
	if err != nil {
		return err
	}
	return c.json(map[string]string{"passphrase": pass})
}

func (c *call) srtDelete() error {
	err := c.changeVideo("srt_deleted", func(tx pgx.Tx, s *station) (any, error) {
		_, err := tx.Exec(c.ctx(), `UPDATE stations SET srt_secret = '' WHERE id = $1`, s.ID)
		return nil, err
	})
	if err != nil {
		return err
	}
	return c.done()
}

type targetInput struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Key     string `json:"key"` // empty: unchanged
	Enabled *bool  `json:"enabled,omitempty"`
}

func (in *targetInput) check(key string) error {
	in.URL, in.Key, in.Name = strings.TrimSpace(in.URL), strings.TrimSpace(in.Key), strings.TrimSpace(in.Name)
	if len(in.URL) > 500 || len(in.Key) > 500 || len(in.Name) > 100 {
		return invalid("the name, address or key is too long")
	}
	if _, err := rtmp.ParseAddress(in.URL, key); err != nil {
		return fail(http.StatusBadRequest, "target_address", err.Error())
	}
	if in.Name == "" {
		u, _ := url.Parse(in.URL)
		in.Name = u.Hostname()
	}
	return nil
}

func (c *call) targetCreate() error {
	var in targetInput
	if err := c.read(&in); err != nil {
		return err
	}
	if strings.TrimSpace(in.Key) == "" {
		return fail(http.StatusBadRequest, "target_key", "the stream key of the platform is missing")
	}
	if err := in.check(in.Key); err != nil {
		return err
	}
	id := randomToken(10)
	err := c.changeVideo("video_target_added", func(tx pgx.Tx, s *station) (any, error) {
		if len(s.Targets) >= maxTargets {
			return nil, fail(http.StatusConflict, "too_many_targets", "a station can send to at most five platforms")
		}
		_, err := tx.Exec(c.ctx(), `INSERT INTO video_targets (id, station_id, name, url, secret, enabled, created_at) VALUES ($1, $2, $3, $4, $5, $6, $7)`,
			id, s.ID, in.Name, in.URL, c.S.box.seal(in.Key), in.Enabled == nil || *in.Enabled, time.Now())
		return map[string]string{"name": in.Name, "url": in.URL}, err
	})
	if err != nil {
		return err
	}
	c.W.WriteHeader(http.StatusCreated)
	return c.json(map[string]string{"id": id})
}

// target finds the platform in the path.
func (c *call) target(s *station) (*videoTarget, error) {
	for i := range s.Targets {
		if s.Targets[i].ID == c.R.PathValue("target") {
			return &s.Targets[i], nil
		}
	}
	return nil, errNotFound
}

func (c *call) targetUpdate() error {
	var in targetInput
	if err := c.read(&in); err != nil {
		return err
	}
	if err := in.check("x"); err != nil {
		return err
	}
	err := c.changeVideo("video_target_changed", func(tx pgx.Tx, s *station) (any, error) {
		t, err := c.target(s)
		if err != nil {
			return nil, err
		}
		secret, enabled := t.secret, t.Enabled
		if in.Key != "" {
			secret = c.S.box.seal(in.Key)
		} else if in.URL != t.URL { // otherwise the key could be sent to a server of somebody else
			return nil, fail(http.StatusBadRequest, "target_key", "enter the stream key again when the address changes")
		}
		if in.Enabled != nil {
			enabled = *in.Enabled
		}
		_, err = tx.Exec(c.ctx(), `UPDATE video_targets SET name = $2, url = $3, secret = $4, enabled = $5 WHERE id = $1`, t.ID, in.Name, in.URL, secret, enabled)
		return map[string]any{"name": in.Name, "url": in.URL, "enabled": enabled}, err
	})
	if err != nil {
		return err
	}
	return c.done()
}

func (c *call) targetDelete() error {
	err := c.changeVideo("video_target_deleted", func(tx pgx.Tx, s *station) (any, error) {
		t, err := c.target(s)
		if err != nil {
			return nil, err
		}
		_, err = tx.Exec(c.ctx(), `DELETE FROM video_targets WHERE id = $1`, t.ID)
		return map[string]string{"name": t.Name}, err
	})
	if err != nil {
		return err
	}
	return c.done()
}
