package panel

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"rootstation.com/broadcast-server/internal/backup"
	"rootstation.com/broadcast-server/internal/config"
)

type limitSettings struct {
	MaxListeners      int  `json:"max_listeners"`
	MaxListenersPerIP int  `json:"max_listeners_per_ip"`
	PublicStatus      bool `json:"public_status"`
	HideListeners     bool `json:"hide_listeners"`
	MaxViewers        int  `json:"max_viewers"` // of all video stations together
	VideoMbps         int  `json:"video_mbps"`  // radio shares the line with video; 0: no limit
}

type retentionSettings struct {
	IPDays      int `json:"ip_days"`
	SessionDays int `json:"session_days"`
	AuditDays   int `json:"audit_days"`
	MinGroup    int `json:"min_group"`
}

type geoSettings struct {
	AccountID  string `json:"account_id"`
	LicenseKey string `json:"license_key"` // encrypted in the database, masked in answers
}

type lawSettings struct {
	Enabled       bool   `json:"enabled"`
	RetentionDays int    `json:"retention_days"`
	PerRequestHLS bool   `json:"per_request_hls"`
	TSAURL        string `json:"tsa_url"`
	TSAUser       string `json:"tsa_user"`
	TSAPassword   string `json:"tsa_password"` // encrypted
}

type generalSettings struct {
	Timezone string `json:"timezone"` // days in reports begin at midnight here
}

type accountSettings struct {
	TwoFactor string `json:"two_factor"` // who must use it: "" (nobody), "admins" or "all"
}

// defaultHome is the page at / of the stream domain until the administrator writes another.
//
//go:embed home.html
var defaultHome string

type homeSettings struct {
	HTML      string `json:"html"`      // stored empty: defaultHome
	Directory bool   `json:"directory"` // list of the public station pages at /stations
}

type settings struct {
	General   generalSettings   `json:"general"`
	Limits    limitSettings     `json:"limits"`
	TLS       config.TLS        `json:"tls"`
	Retention retentionSettings `json:"retention"`
	Geo       geoSettings       `json:"geo"`
	Law5651   lawSettings       `json:"law5651"`
	Home      homeSettings      `json:"home"`
	Backup    backup.Settings   `json:"backup"`
	Accounts  accountSettings   `json:"accounts"`
}

func defaultSettings() *settings {
	return &settings{
		General:   generalSettings{Timezone: "Europe/Istanbul"},
		Limits:    limitSettings{MaxListenersPerIP: 100, PublicStatus: true, VideoMbps: 500},
		Retention: retentionSettings{IPDays: 7, SessionDays: 90, AuditDays: 365, MinGroup: 10},
		Law5651:   lawSettings{RetentionDays: 365},
		Home:      homeSettings{HTML: defaultHome},
		Backup:    backup.Defaults(),
	}
}

func (s *settings) sections() map[string]any {
	return map[string]any{"general": &s.General, "limits": &s.Limits, "tls": &s.TLS, "retention": &s.Retention, "geo": &s.Geo, "law5651": &s.Law5651, "home": &s.Home, "backup": &s.Backup, "accounts": &s.Accounts}
}

func (s *settings) validate() error {
	r := s.Retention
	if _, err := time.LoadLocation(s.General.Timezone); err != nil || s.General.Timezone == "" {
		return invalid("unknown time zone")
	}
	if s.Limits.MaxListeners < 0 || s.Limits.MaxListenersPerIP < 0 || s.Limits.MaxViewers < 0 || s.Limits.VideoMbps < 0 {
		return invalid("limits must not be negative")
	}
	if r.IPDays < 1 || r.IPDays > 90 || r.SessionDays < 1 || r.SessionDays > 730 || r.AuditDays < 30 || r.AuditDays > 3650 || r.MinGroup < 2 || r.MinGroup > 1000 {
		return invalid("a retention time is out of range")
	}
	if l := s.Law5651; l.RetentionDays < 365 || l.RetentionDays > 730 {
		return invalid("5651 records are kept for 365 to 730 days")
	}
	if u := s.Law5651.TSAURL; u != "" {
		if p, err := url.Parse(u); err != nil || p.Scheme != "http" && p.Scheme != "https" || p.Host == "" {
			return invalid("invalid timestamp service address")
		}
	}
	if a := s.Accounts.TwoFactor; a != "" && a != "admins" && a != "all" {
		return invalid("unknown value for two_factor")
	}
	if err := s.Backup.Validate(); err != nil {
		return invalid("%v", err)
	}
	snap := config.Snapshot{TLS: s.TLS, HomePage: s.Home.HTML}
	if err := snap.Validate(); err != nil {
		return invalid("%v", err)
	}
	return nil
}

type querier interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func loadSettings(ctx context.Context, q querier) (*settings, error) {
	s := defaultSettings()
	rows, err := q.Query(ctx, `SELECT key, value::text FROM settings`)
	if err != nil {
		return nil, err
	}
	sec := s.sections()
	var k, v string
	_, err = pgx.ForEachRow(rows, []any{&k, &v}, func() error {
		if p := sec[k]; p != nil {
			return json.Unmarshal([]byte(v), p)
		}
		return nil
	})
	if s.Home.HTML == "" {
		s.Home.HTML = defaultHome
	}
	return s, err
}

func (s *Server) settings(ctx context.Context) (*settings, error) { return loadSettings(ctx, s.db) }

// saveSettings writes only the named sections.
func saveSettings(ctx context.Context, tx pgxExec, s *settings, names ...string) error {
	sec := s.sections()
	for _, k := range names {
		if _, err := tx.Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1, $2) ON CONFLICT (key) DO UPDATE SET value = excluded.value`, k, sec[k]); err != nil {
			return err
		}
	}
	return nil
}

// seedSettings takes the domains from the environment on the first start only.
func (s *Server) seedSettings(ctx context.Context) error {
	set := defaultSettings()
	set.TLS = config.TLS{StreamDomain: s.cfg.StreamDomain, PanelDomain: s.cfg.PanelDomain, Email: s.cfg.ACMEEmail}
	if err := set.validate(); err != nil {
		return err
	}
	for k, v := range set.sections() {
		if _, err := s.db.Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1, $2) ON CONFLICT DO NOTHING`, k, v); err != nil {
			return err
		}
	}
	return nil
}

const secretMask = "********"

// secrets are encrypted in the database and never shown again.
func (s *settings) secrets() []*string {
	return []*string{&s.Geo.LicenseKey, &s.Law5651.TSAPassword, &s.Backup.Passphrase, &s.Backup.Remote.SecretKey}
}

func (s *settings) masked() *settings {
	c := *s
	for _, p := range c.secrets() {
		if *p != "" {
			*p = secretMask
		}
	}
	return &c
}

// logged is the section for the activity log: without secrets, and of the home
// page only the size.
func (s *settings) logged(section string) any {
	if section == "home" {
		return map[string]any{"bytes": len(s.Home.HTML), "directory": s.Home.Directory}
	}
	return s.masked().sections()[section]
}

func (c *call) settingsGet() error {
	s, err := c.S.settings(c.ctx())
	if err != nil {
		return err
	}
	return c.json(s.masked())
}

func (c *call) settingsPut() error {
	section := c.R.PathValue("section")
	var in struct {
		Value  json.RawMessage `json:"value"`
		Reason string          `json:"reason"`
		// Password of the user, only for changes that could expose all data.
		Password string `json:"password"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	err := c.tx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(c.ctx(), `SELECT pg_advisory_xact_lock(727275)`); err != nil { // one change at a time
			return err
		}
		s, err := loadSettings(c.ctx(), tx)
		if err != nil {
			return err
		}
		old := *s
		p := s.sections()[section]
		if p == nil {
			return errNotFound
		}
		if err := json.Unmarshal(in.Value, p); err != nil {
			return invalid("%v", err)
		}
		// The mask means "unchanged"; anything else is a new secret.
		before := old.secrets()
		for i, now := range s.secrets() {
			if *now == secretMask {
				*now = *before[i]
			}
			if *now == *before[i] { // also those of other sections, which are encrypted already
				continue
			}
			if now == &s.Backup.Passphrase && *now != "" && utf8.RuneCountInString(*now) < backup.MinPassphrase {
				return fail(http.StatusBadRequest, "short_passphrase", "the passphrase needs at least 12 characters")
			}
			if *now != "" && (now == &s.Backup.Passphrase || now == &s.Backup.Remote.SecretKey) {
				to, err := c.S.backupKey(c.ctx())
				if err != nil {
					return err
				}
				if *now, err = backup.Seal(to, *now); err != nil {
					return err
				}
				continue
			}
			*now = c.S.box.seal(*now)
		}
		if c.Key && s.Accounts != old.Accounts {
			return errNoKey
		}
		if s.Backup != old.Backup { // backups can be read elsewhere or deleted by a change
			if c.Key {
				return errNoKey
			}
			if err := c.confirmPassword(in.Password); err != nil {
				return err
			}
		}
		if s.Retention != old.Retention || s.Law5651.RetentionDays != old.Law5651.RetentionDays || s.Law5651.Enabled != old.Law5651.Enabled {
			if len(in.Reason) < 5 {
				return fail(http.StatusBadRequest, "reason", "give a reason for this change")
			}
		}
		if s.Home.HTML = strings.ReplaceAll(s.Home.HTML, "\x00", ""); strings.TrimSpace(s.Home.HTML) == "" { // PostgreSQL stores no zero bytes
			s.Home.HTML = ""
		}
		if err := s.validate(); err != nil {
			return err
		}
		if err := saveSettings(c.ctx(), tx, s, section); err != nil {
			return err
		}
		if _, err := c.S.buildSnapshot(c.ctx(), tx); err != nil {
			return invalid("%v", err)
		}
		return c.audit(tx, "settings_changed", section, map[string]any{"reason": in.Reason, "before": old.logged(section), "after": s.logged(section)})
	})
	if err != nil {
		return err
	}
	c.S.changed()
	if section == "law5651" {
		poke(c.S.archiveNow)
	}
	if section == "geo" {
		poke(c.S.geoNow)
	}
	return c.done()
}

type ipBlock struct {
	ID      int64     `json:"id"`
	Prefix  string    `json:"prefix"`
	Reason  string    `json:"reason"`
	Expires time.Time `json:"expires_at"`
	Created time.Time `json:"created_at"`
}

func (c *call) blockList() error {
	rows, err := c.S.db.Query(c.ctx(), `SELECT id, prefix::text, reason, expires_at, created_at FROM ip_blocks WHERE expires_at > now() ORDER BY id DESC`)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (b ipBlock, err error) {
		return b, r.Scan(&b.ID, &b.Prefix, &b.Reason, &b.Expires, &b.Created)
	})
	if err != nil {
		return err
	}
	return c.json(append([]ipBlock{}, list...))
}

func parsePrefix(s string) (netip.Prefix, error) {
	if a, err := netip.ParseAddr(s); err == nil {
		a = a.Unmap()
		return netip.PrefixFrom(a, a.BitLen()), nil
	}
	p, err := netip.ParsePrefix(s)
	if err != nil {
		return p, err
	}
	if p = p.Masked(); p.Addr().Is4() && p.Bits() < 8 || p.Addr().Is6() && p.Bits() < 24 {
		return p, errors.New("range too large")
	}
	return p, nil
}

func (c *call) blockCreate() error {
	var in struct {
		Prefix string  `json:"prefix"`
		Reason string  `json:"reason"`
		Hours  float64 `json:"hours"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	p, err := parsePrefix(in.Prefix)
	if err != nil {
		return invalid("invalid address: %v", err)
	}
	if in.Hours <= 0 || in.Hours > 24*365 || in.Reason == "" {
		return invalid("a reason and an end within one year are required")
	}
	if p.Contains(c.ip()) {
		return fail(http.StatusBadRequest, "own_address", "this would block your own address")
	}
	err = c.tx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(c.ctx(), `INSERT INTO ip_blocks (prefix, reason, expires_at) VALUES ($1, $2, $3)`, p, in.Reason, time.Now().Add(time.Duration(in.Hours*float64(time.Hour)))); err != nil {
			return err
		}
		return c.audit(tx, "ip_blocked", p.String(), map[string]any{"reason": in.Reason, "hours": in.Hours})
	})
	if err != nil {
		return err
	}
	c.S.changed()
	return c.done()
}

func (c *call) blockDelete() error {
	id, err := c.pathID()
	if err != nil {
		return err
	}
	err = c.tx(func(tx pgx.Tx) error {
		var p string
		if err := tx.QueryRow(c.ctx(), `DELETE FROM ip_blocks WHERE id = $1 RETURNING prefix::text`, id).Scan(&p); err != nil {
			return err
		}
		return c.audit(tx, "ip_unblocked", p, nil)
	})
	if err != nil {
		return err
	}
	c.S.changed()
	return c.done()
}

type auditEntry struct {
	ID     int64           `json:"id"`
	At     time.Time       `json:"at"`
	Actor  string          `json:"actor"`
	Action string          `json:"action"`
	Target string          `json:"target"`
	Detail json.RawMessage `json:"detail"`
}

func (c *call) auditList() error {
	before := int64(1) << 62
	if v := c.R.URL.Query().Get("before"); v != "" {
		if err := json.Unmarshal([]byte(v), &before); err != nil {
			return invalid("before must be a number")
		}
	}
	rows, err := c.S.db.Query(c.ctx(), `SELECT id, at, actor, action, target, detail FROM audit_log WHERE id < $1 ORDER BY id DESC LIMIT 100`, before)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (a auditEntry, err error) {
		return a, r.Scan(&a.ID, &a.At, &a.Actor, &a.Action, &a.Target, &a.Detail)
	})
	if err != nil {
		return err
	}
	return c.json(append([]auditEntry{}, list...))
}
