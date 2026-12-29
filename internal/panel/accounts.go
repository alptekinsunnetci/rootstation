package panel

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"net/mail"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"rsc.io/qr"

	"rootstation.com/broadcast-server/internal/auth"
)

const (
	sessionCookie = "rsbs_session"
	sessionIdle   = 12 * time.Hour
	sessionMax    = 7 * 24 * time.Hour
	minPassword   = 10
)

type user struct {
	ID       int64    `json:"id"`
	Email    string   `json:"email"`
	Name     string   `json:"name"`
	Role     string   `json:"role"`
	TOTP     bool     `json:"totp_enabled"`
	Disabled bool     `json:"disabled"`
	Stations []string `json:"stations"`
	// MustTOTP: the administrator requires the second factor from this user.
	MustTOTP     bool `json:"totp_required"`
	RecoveryLeft int  `json:"recovery_codes_left"`

	hash, secret string
	lastStep     int64
	recovery     []string
}

func (u *user) admin() bool { return u.Role == "admin" }

const userColumns = `u.id, u.email, u.name, u.role, u.totp_enabled, u.disabled,
	coalesce((SELECT array_agg(station_id ORDER BY station_id) FROM station_owners o WHERE o.user_id = u.id), '{}'),
	coalesce((SELECT value->>'two_factor' = 'all' OR value->>'two_factor' = 'admins' AND u.role = 'admin' FROM settings WHERE key = 'accounts'), false),
	u.password_hash, u.totp_secret, u.totp_last_step, u.recovery_codes`

func scanUser(r pgx.Row) (*user, error) {
	u := &user{}
	err := r.Scan(&u.ID, &u.Email, &u.Name, &u.Role, &u.TOTP, &u.Disabled, &u.Stations, &u.MustTOTP, &u.hash, &u.secret, &u.lastStep, &u.recovery)
	u.RecoveryLeft = len(u.recovery)
	return u, err
}

var errSignIn = fail(http.StatusUnauthorized, "sign_in", "sign in first")

// signedIn accepts a session cookie or an API key.
func signedIn(next handler) handler {
	return func(c *call) error {
		var row pgx.Row
		if t, ok := strings.CutPrefix(c.R.Header.Get("Authorization"), "Bearer "); ok {
			c.Key = true
			row = c.S.db.QueryRow(c.ctx(), `WITH k AS (UPDATE api_keys SET last_used = now()
				WHERE key_hash = $1 AND (expires_at IS NULL OR expires_at > now()) RETURNING user_id)
				SELECT `+userColumns+` FROM users u JOIN k ON k.user_id = u.id`, tokenHash(t))
		} else {
			ck, err := c.R.Cookie(sessionCookie)
			if err != nil {
				return errSignIn
			}
			// SameSite=Strict already stops cross-site requests; this header is a second barrier.
			if c.R.Method != http.MethodGet && c.R.Header.Get("X-Requested-With") != "rsbs" {
				return fail(http.StatusForbidden, "csrf", "missing X-Requested-With header")
			}
			row = c.S.db.QueryRow(c.ctx(), `WITH s AS (UPDATE sessions SET last_seen = now()
				WHERE token_hash = $1 AND expires_at > now() AND last_seen > $2 RETURNING user_id)
				SELECT `+userColumns+` FROM users u JOIN s ON s.user_id = u.id`, tokenHash(ck.Value), time.Now().Add(-sessionIdle))
		}
		u, err := scanUser(row)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && u.Disabled {
			return errSignIn
		}
		if err != nil {
			return err
		}
		c.User = u
		c.W.Header().Set("X-Rsbs-Account", "user:"+strconv.FormatInt(u.ID, 10))
		return next(c)
	}
}

// enrolled refuses everything to a user who still has to set up the second
// factor that the administrator requires. API keys cannot have one.
func enrolled(next handler) handler {
	return func(c *call) error {
		if c.User.MustTOTP && !c.User.TOTP && !c.Key {
			return fail(http.StatusForbidden, "totp_setup", "set up two-factor sign-in first")
		}
		return next(c)
	}
}

func adminOnly(next handler) handler {
	return func(c *call) error {
		if !c.User.admin() {
			return errForbidden
		}
		return next(c)
	}
}

// noKey refuses API keys.
func noKey(next handler) handler {
	return func(c *call) error {
		if c.Key {
			return errNoKey
		}
		return next(c)
	}
}

var errNoKey = fail(http.StatusForbidden, "no_key", "this is not possible with an API key")

func (s *Server) setupNeeded(ctx context.Context) bool {
	var n int
	err := s.db.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&n)
	return err == nil && n == 0
}

func (c *call) setupState() error {
	return c.json(map[string]any{"needed": c.S.setupNeeded(c.ctx()), "source_code_url": c.S.cfg.SourceURL, "version": c.S.cfg.Version})
}

func checkEmail(e string) (string, error) {
	a, err := mail.ParseAddress(strings.TrimSpace(e))
	if err != nil || a.Name != "" || len(a.Address) > 254 {
		return "", fail(http.StatusBadRequest, "email", "invalid e-mail address")
	}
	return a.Address, nil
}

func hashNew(pw string) (string, error) {
	if len([]rune(pw)) < minPassword || len(pw) > 256 {
		return "", fail(http.StatusBadRequest, "weak_password", "the password needs at least 10 characters")
	}
	return auth.HashPassword(pw)
}

func (c *call) setup() error {
	var in struct {
		Code, Email, Password, Name string
		StreamDomain                string `json:"stream_domain"`
		PanelDomain                 string `json:"panel_domain"`
		TurkishHost                 bool   `json:"turkish_host"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	c.S.setupMu.Lock() // only one first administrator
	defer c.S.setupMu.Unlock()
	if !c.S.setupNeeded(c.ctx()) {
		return fail(http.StatusConflict, "setup_done", "setup is already complete")
	}
	try, err := c.S.logins.Begin(c.ip(), "setup")
	if err != nil {
		return err
	}
	if in.Code = strings.TrimSpace(in.Code); in.Code == "" || c.S.cfg.SetupCode == "" || !bytes.Equal(tokenHash(in.Code), tokenHash(c.S.cfg.SetupCode)) {
		try.Failed()
		return fail(http.StatusForbidden, "setup_code", "wrong setup code")
	}
	try.Passed()
	email, err := checkEmail(in.Email)
	if err != nil {
		return err
	}
	h, err := hashNew(in.Password)
	if err != nil {
		return err
	}
	set, err := c.S.settings(c.ctx()) // nobody else can change them yet
	if err != nil {
		return err
	}
	if in.StreamDomain != "" {
		set.TLS.StreamDomain = strings.ToLower(in.StreamDomain)
	}
	if in.PanelDomain != "" {
		set.TLS.PanelDomain = strings.ToLower(in.PanelDomain)
	}
	if set.TLS.Email == "" {
		set.TLS.Email = email
	}
	set.Law5651.Enabled = in.TurkishHost
	if err := set.validate(); err != nil {
		return err
	}
	var id int64
	err = c.tx(func(tx pgx.Tx) error {
		if err := tx.QueryRow(c.ctx(), `INSERT INTO users (email, name, role, password_hash) VALUES ($1, $2, 'admin', $3) RETURNING id`, email, in.Name, h).Scan(&id); err != nil {
			return err
		}
		if err := saveSettings(c.ctx(), tx, set, "tls", "law5651"); err != nil {
			return err
		}
		return c.audit(tx, "setup", email, map[string]any{"turkish_host": in.TurkishHost})
	})
	if err != nil {
		return err
	}
	c.S.changed()
	poke(c.S.archiveNow)
	return c.startSession(id)
}

// dummyHash makes a login with an unknown e-mail take as long as a real one.
var dummyHash, _ = auth.HashPassword("no such user")

func (c *call) login() error {
	var in struct{ Email, Password, Code string }
	if err := c.read(&in); err != nil {
		return err
	}
	u, err := scanUser(c.S.db.QueryRow(c.ctx(), `SELECT `+userColumns+` FROM users u WHERE lower(email) = lower($1)`, strings.TrimSpace(in.Email)))
	if errors.Is(err, pgx.ErrNoRows) {
		u = &user{Email: in.Email, hash: dummyHash, Disabled: true}
	} else if err != nil {
		return err
	}
	if ok, err := c.checkPassword(u, in.Password); err != nil {
		return err
	} else if !ok {
		return fail(http.StatusUnauthorized, "wrong_login", "wrong e-mail or password")
	}
	if u.TOTP {
		if in.Code == "" {
			return fail(http.StatusUnauthorized, "totp_required", "enter the code of your authenticator app")
		}
		if ok, err := c.checkSecondFactor(u, in.Code); err != nil {
			return err
		} else if !ok {
			return fail(http.StatusUnauthorized, "totp_wrong", "wrong code")
		}
	}
	c.User = u
	if err := c.audit(c.S.db, "login", u.Email, nil); err != nil {
		return err
	}
	return c.startSession(u.ID)
}

// account names u for the limits on wrong attempts. It is the same whether or
// not the account exists.
func (u *user) account() string {
	return string(tokenHash(strings.ToLower(strings.TrimSpace(u.Email))))
}

func (c *call) checkPassword(u *user, pw string) (bool, error) {
	try, err := c.S.logins.Begin(c.ip(), u.account())
	if err != nil {
		return false, err
	}
	ok, err := c.S.verifier.Verify(u.hash, pw)
	switch {
	case err != nil:
		try.Cancel()
	case ok && !u.Disabled:
		try.Passed()
		return true, nil
	default:
		try.Failed()
	}
	return false, err
}

// checkSecondFactor limits attempts and records failures: whoever gets here
// already has the password or a session.
func (c *call) checkSecondFactor(u *user, code string) (bool, error) {
	try, err := c.S.codes.Begin(c.ip(), u.account())
	if err != nil {
		return false, err
	}
	ok, err := c.useCode(u, code)
	switch {
	case err != nil:
		try.Cancel()
		return false, err
	case ok:
		try.Passed()
		return true, nil
	}
	try.Failed()
	as := *c
	as.User = u
	return false, as.audit(c.S.db, "wrong_code", u.Email, nil)
}

// useCode accepts an authenticator code once, or a recovery code once.
func (c *call) useCode(u *user, code string) (bool, error) {
	secret, err := c.S.box.open(u.secret)
	if err != nil {
		return false, err
	}
	if step, ok := checkTOTP(secret, code, u.lastStep, time.Now()); ok {
		t, err := c.S.db.Exec(c.ctx(), `UPDATE users SET totp_last_step = $2 WHERE id = $1 AND totp_last_step < $2`, u.ID, step)
		return err == nil && t.RowsAffected() == 1, err
	}
	h := base64.RawStdEncoding.EncodeToString(tokenHash(normalizeRecovery(code)))
	if !slices.Contains(u.recovery, h) {
		return false, nil
	}
	t, err := c.S.db.Exec(c.ctx(), `UPDATE users SET recovery_codes = array_remove(recovery_codes, $2) WHERE id = $1 AND $2 = ANY (recovery_codes)`, u.ID, h)
	return err == nil && t.RowsAffected() == 1, err
}

func normalizeRecovery(s string) string {
	return strings.ToLower(strings.NewReplacer(" ", "", "-", "").Replace(s))
}

func (c *call) startSession(userID int64) error {
	token := randomToken(40)
	if _, err := c.S.db.Exec(c.ctx(), `INSERT INTO sessions (token_hash, user_id, expires_at) VALUES ($1, $2, $3)`, tokenHash(token), userID, time.Now().Add(sessionMax)); err != nil {
		return err
	}
	c.setCookie(token, int(sessionMax.Seconds()))
	u, err := scanUser(c.S.db.QueryRow(c.ctx(), `SELECT `+userColumns+` FROM users u WHERE id = $1`, userID))
	if err != nil {
		return err
	}
	c.W.Header().Set("X-Rsbs-Account", "user:"+strconv.FormatInt(u.ID, 10))
	return c.json(u)
}

func (c *call) setCookie(v string, age int) {
	http.SetCookie(c.W, &http.Cookie{Name: sessionCookie, Value: v, Path: "/", MaxAge: age, HttpOnly: true,
		SameSite: http.SameSiteStrictMode, Secure: c.R.Header.Get("X-Forwarded-Proto") == "https"})
}

func (c *call) logout() error {
	if ck, err := c.R.Cookie(sessionCookie); err == nil {
		if _, err := c.S.db.Exec(c.ctx(), `DELETE FROM sessions WHERE token_hash = $1`, tokenHash(ck.Value)); err != nil {
			return err
		}
	}
	c.setCookie("", -1)
	return c.done()
}

func (c *call) me() error { return c.json(c.User) }

// confirmPassword protects account changes against a stolen session.
func (c *call) confirmPassword(pw string) error {
	ok, err := c.checkPassword(c.User, pw)
	if err == nil && !ok {
		err = fail(http.StatusForbidden, "wrong_password", "wrong password")
	}
	return err
}

func (c *call) changePassword() error {
	var in struct{ Current, New string }
	if err := c.read(&in); err != nil {
		return err
	}
	if err := c.confirmPassword(in.Current); err != nil {
		return err
	}
	h, err := hashNew(in.New)
	if err != nil {
		return err
	}
	err = c.tx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(c.ctx(), `UPDATE users SET password_hash = $2 WHERE id = $1`, c.User.ID, h); err != nil {
			return err
		}
		if err := c.endOtherSessions(tx); err != nil {
			return err
		}
		// Whoever knew the password or had a session may have made keys.
		if _, err := tx.Exec(c.ctx(), `DELETE FROM api_keys WHERE user_id = $1`, c.User.ID); err != nil {
			return err
		}
		return c.audit(tx, "password_changed", c.User.Email, nil)
	})
	if err != nil {
		return err
	}
	return c.done()
}

func (c *call) endOtherSessions(tx pgx.Tx) error {
	keep := []byte{}
	if ck, err := c.R.Cookie(sessionCookie); err == nil {
		keep = tokenHash(ck.Value)
	}
	_, err := tx.Exec(c.ctx(), `DELETE FROM sessions WHERE user_id = $1 AND token_hash <> $2`, c.User.ID, keep)
	return err
}

func (c *call) totpStart() error {
	if c.User.TOTP {
		return fail(http.StatusConflict, "totp_on", "two-factor sign-in is already on")
	}
	secret := randomToken(32)
	if _, err := c.S.db.Exec(c.ctx(), `UPDATE users SET totp_secret = $2, totp_last_step = 0 WHERE id = $1`, c.User.ID, c.S.box.seal(secret)); err != nil {
		return err
	}
	uri := totpURI(secret, c.User.Email)
	code, err := qr.Encode(uri, qr.M)
	if err != nil {
		return err
	}
	// Not code.Image: it ignores the scale and draws a code too small to read.
	return c.json(map[string]string{"secret": strings.ToUpper(secret), "uri": uri, "qr": "data:image/png;base64," + base64.StdEncoding.EncodeToString(code.PNG())})
}

func (c *call) totpEnable() error {
	var in struct{ Code string }
	if err := c.read(&in); err != nil {
		return err
	}
	secret, err := c.S.box.open(c.User.secret)
	if err != nil {
		return err
	}
	step, ok := checkTOTP(secret, in.Code, 0, time.Now())
	if c.User.TOTP || secret == "" || !ok {
		return fail(http.StatusBadRequest, "totp_wrong", "wrong code")
	}
	plain, hashed := newRecoveryCodes()
	err = c.tx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(c.ctx(), `UPDATE users SET totp_enabled = true, totp_last_step = $2, recovery_codes = $3 WHERE id = $1`, c.User.ID, step, hashed); err != nil {
			return err
		}
		if err := c.endOtherSessions(tx); err != nil { // they were opened with the password alone
			return err
		}
		return c.audit(tx, "totp_enabled", c.User.Email, nil)
	})
	if err != nil {
		return err
	}
	return c.json(map[string]any{"recovery_codes": plain})
}

func newRecoveryCodes() (plain, hashed []string) {
	for range 8 {
		t := randomToken(10)
		plain = append(plain, t[:5]+"-"+t[5:])
		hashed = append(hashed, base64.RawStdEncoding.EncodeToString(tokenHash(t)))
	}
	return plain, hashed
}

// recoveryRenew replaces all recovery codes.
func (c *call) recoveryRenew() error {
	var in struct{ Password string }
	if err := c.read(&in); err != nil {
		return err
	}
	if !c.User.TOTP {
		return fail(http.StatusConflict, "totp_needed", "turn on two-factor sign-in first")
	}
	if err := c.confirmPassword(in.Password); err != nil {
		return err
	}
	plain, hashed := newRecoveryCodes()
	err := c.tx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(c.ctx(), `UPDATE users SET recovery_codes = $2 WHERE id = $1 AND totp_enabled`, c.User.ID, hashed); err != nil {
			return err
		}
		return c.audit(tx, "recovery_renewed", c.User.Email, nil)
	})
	if err != nil {
		return err
	}
	return c.json(map[string]any{"recovery_codes": plain})
}

func (c *call) totpDisable() error {
	if c.User.MustTOTP {
		return fail(http.StatusConflict, "totp_forced", "the administrator requires two-factor sign-in")
	}
	var in struct{ Password string }
	if err := c.read(&in); err != nil {
		return err
	}
	if err := c.confirmPassword(in.Password); err != nil {
		return err
	}
	err := c.tx(func(tx pgx.Tx) error { return c.clearTOTP(tx, c.User.ID, c.User.Email) })
	if err != nil {
		return err
	}
	return c.done()
}

func (c *call) clearTOTP(tx pgx.Tx, id int64, email string) error {
	if _, err := tx.Exec(c.ctx(), `UPDATE users SET totp_enabled = false, totp_secret = '', recovery_codes = '{}', totp_last_step = 0 WHERE id = $1`, id); err != nil {
		return err
	}
	return c.audit(tx, "totp_disabled", email, nil)
}

func (c *call) userList() error {
	rows, err := c.S.db.Query(c.ctx(), `SELECT `+userColumns+` FROM users u ORDER BY lower(email)`)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*user, error) { return scanUser(r) })
	if err != nil {
		return err
	}
	// The setup starts a session without an entry in the log, and old entries of the log are deleted.
	last := map[int64]*time.Time{}
	rows, err = c.S.db.Query(c.ctx(), `SELECT user_id, max(at) FROM (SELECT user_id, at FROM audit_log WHERE action = 'login' AND user_id IS NOT NULL
		UNION ALL SELECT user_id, created_at FROM sessions) AS s GROUP BY user_id`)
	if err != nil {
		return err
	}
	var id int64
	var at time.Time
	if _, err := pgx.ForEachRow(rows, []any{&id, &at}, func() error { t := at; last[id] = &t; return nil }); err != nil {
		return err
	}
	type entry struct {
		*user
		LastLogin *time.Time `json:"last_login"`
	}
	out := make([]entry, len(list))
	for i, u := range list {
		out[i] = entry{u, last[u.ID]}
	}
	return c.json(out)
}

type userInput struct {
	Email     string   `json:"email"`
	Name      string   `json:"name"`
	Role      string   `json:"role"`
	Password  string   `json:"password"`
	Disabled  bool     `json:"disabled"`
	Stations  []string `json:"stations"`
	ResetTOTP bool     `json:"reset_totp"`
}

func (c *call) setOwnerships(tx pgx.Tx, id int64, stations []string) error {
	if _, err := tx.Exec(c.ctx(), `DELETE FROM station_owners WHERE user_id = $1`, id); err != nil {
		return err
	}
	_, err := tx.Exec(c.ctx(), `INSERT INTO station_owners (station_id, user_id) SELECT unnest($2::text[]), $1`, id, stations)
	return err
}

func (c *call) userCreate() error {
	var in userInput
	if err := c.read(&in); err != nil {
		return err
	}
	if c.Key && in.Role != "owner" {
		return errNoKey
	}
	email, err := checkEmail(in.Email)
	if err != nil {
		return err
	}
	h, err := hashNew(in.Password)
	if err != nil {
		return err
	}
	var id int64
	err = c.tx(func(tx pgx.Tx) error {
		if err := tx.QueryRow(c.ctx(), `INSERT INTO users (email, name, role, password_hash, disabled) VALUES ($1, $2, $3, $4, $5) RETURNING id`,
			email, in.Name, in.Role, h, in.Disabled).Scan(&id); err != nil {
			return err
		}
		if err := c.setOwnerships(tx, id, in.Stations); err != nil {
			return err
		}
		return c.audit(tx, "user_created", email, map[string]any{"role": in.Role, "stations": in.Stations})
	})
	if err != nil {
		return err
	}
	c.W.WriteHeader(http.StatusCreated)
	return c.json(map[string]int64{"id": id})
}

func (c *call) pathID() (int64, error) {
	id, err := strconv.ParseInt(c.R.PathValue("id"), 10, 64)
	if err != nil {
		return 0, errNotFound
	}
	return id, nil
}

func (c *call) userUpdate() error {
	id, err := c.pathID()
	if err != nil {
		return err
	}
	var in userInput
	if err := c.read(&in); err != nil {
		return err
	}
	email, err := checkEmail(in.Email)
	if err != nil {
		return err
	}
	if id == c.User.ID && (in.Role != "admin" || in.Disabled) {
		return fail(http.StatusBadRequest, "own_account", "you cannot remove your own access")
	}
	if id == c.User.ID && (in.Password != "" || in.ResetTOTP) { // there the current password is needed
		return fail(http.StatusBadRequest, "own_password", "change your own password on your account page")
	}
	if c.Key && (in.Role != "owner" || in.ResetTOTP) {
		return errNoKey
	}
	h := ""
	if in.Password != "" {
		if h, err = hashNew(in.Password); err != nil {
			return err
		}
	}
	err = c.tx(func(tx pgx.Tx) error {
		if err := c.keyMayChange(tx, id); err != nil {
			return err
		}
		t, err := tx.Exec(c.ctx(), `UPDATE users SET email = $2, name = $3, role = $4, disabled = $5, password_hash = CASE WHEN $6 = '' THEN password_hash ELSE $6 END WHERE id = $1`,
			id, email, in.Name, in.Role, in.Disabled, h)
		if err != nil {
			return err
		}
		if t.RowsAffected() == 0 {
			return errNotFound
		}
		if err := c.setOwnerships(tx, id, in.Stations); err != nil {
			return err
		}
		if in.ResetTOTP {
			if err := c.clearTOTP(tx, id, email); err != nil {
				return err
			}
		}
		if h != "" || in.Disabled { // a blocked account's API keys do not work, but come back with it
			if _, err := tx.Exec(c.ctx(), `DELETE FROM sessions WHERE user_id = $1`, id); err != nil {
				return err
			}
		}
		if h != "" {
			if _, err := tx.Exec(c.ctx(), `DELETE FROM api_keys WHERE user_id = $1`, id); err != nil {
				return err
			}
		}
		return c.audit(tx, "user_updated", email, map[string]any{"role": in.Role, "disabled": in.Disabled, "stations": in.Stations, "password_reset": h != ""})
	})
	if err != nil {
		return err
	}
	return c.done()
}

// keyMayChange keeps API keys away from the accounts of administrators.
func (c *call) keyMayChange(tx pgx.Tx, id int64) error {
	if !c.Key {
		return nil
	}
	var role string
	if err := tx.QueryRow(c.ctx(), `SELECT role FROM users WHERE id = $1`, id).Scan(&role); err != nil {
		return err
	}
	if role != "owner" {
		return errNoKey
	}
	return nil
}

func (c *call) userDelete() error {
	id, err := c.pathID()
	if err != nil {
		return err
	}
	if id == c.User.ID {
		return fail(http.StatusBadRequest, "own_account", "you cannot delete your own account")
	}
	err = c.tx(func(tx pgx.Tx) error {
		if err := c.keyMayChange(tx, id); err != nil {
			return err
		}
		var email string
		if err := tx.QueryRow(c.ctx(), `DELETE FROM users WHERE id = $1 RETURNING email`, id).Scan(&email); err != nil {
			return err
		}
		return c.audit(tx, "user_deleted", email, nil)
	})
	if err != nil {
		return err
	}
	return c.done()
}

type apiKey struct {
	ID      int64      `json:"id"`
	Name    string     `json:"name"`
	Created time.Time  `json:"created_at"`
	Used    *time.Time `json:"last_used"`
	Expires *time.Time `json:"expires_at"`
}

func (c *call) keyList() error {
	rows, err := c.S.db.Query(c.ctx(), `SELECT id, name, created_at, last_used, expires_at FROM api_keys WHERE user_id = $1 ORDER BY id`, c.User.ID)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (k apiKey, err error) {
		return k, r.Scan(&k.ID, &k.Name, &k.Created, &k.Used, &k.Expires)
	})
	if err != nil {
		return err
	}
	return c.json(append([]apiKey{}, list...))
}

func (c *call) keyCreate() error {
	var in struct {
		Name string `json:"name"`
		Days int    `json:"days"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	if in.Name == "" || in.Days < 0 || in.Days > 3650 {
		return invalid("name is required and days must be 0 to 3650")
	}
	key := "rsbs_" + randomToken(40)
	var exp *time.Time
	if in.Days > 0 {
		t := time.Now().AddDate(0, 0, in.Days)
		exp = &t
	}
	err := c.tx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(c.ctx(), `INSERT INTO api_keys (user_id, name, key_hash, expires_at) VALUES ($1, $2, $3, $4)`, c.User.ID, in.Name, tokenHash(key), exp); err != nil {
			return err
		}
		return c.audit(tx, "api_key_created", in.Name, nil)
	})
	if err != nil {
		return err
	}
	c.W.WriteHeader(http.StatusCreated)
	return c.json(map[string]string{"key": key})
}

func (c *call) keyDelete() error {
	id, err := c.pathID()
	if err != nil {
		return err
	}
	err = c.tx(func(tx pgx.Tx) error {
		var name string
		if err := tx.QueryRow(c.ctx(), `DELETE FROM api_keys WHERE id = $1 AND user_id = $2 RETURNING name`, id, c.User.ID).Scan(&name); err != nil {
			return err
		}
		return c.audit(tx, "api_key_deleted", name, nil)
	})
	if err != nil {
		return err
	}
	return c.done()
}
