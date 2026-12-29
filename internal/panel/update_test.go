package panel

import (
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestHostCommands(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.setup()
	host := func(args ...string) string {
		answer, err := EngineUpdate(t.Context(), e.panel.db.Config().ConnString(), args)
		if err != nil {
			t.Fatal(args, err)
		}
		return answer
	}
	state := func() (s struct {
		U *engineUpdate `json:"engine_update"`
	}) {
		a.do("GET", "/system", nil, 200, &s)
		return s
	}
	at := func(d time.Duration) m { return m{"at": time.Now().Add(d)} }
	if state().U != nil {
		t.Fatal("an update out of nothing")
	}
	a.do("PUT", "/system/engine-update", at(0), 404, nil)
	host("offer", "1.2.3")
	if u := state().U; u == nil || u.Version != "1.2.3" || u.At != nil || !u.Waiting || host("due") != "wait" {
		t.Fatalf("%+v", u)
	}
	a.do("PUT", "/system/engine-update", at(24*365*time.Hour), 400, nil)
	a.do("PUT", "/system/engine-update", at(time.Hour), 204, nil)
	if u := state().U; u.At == nil || host("due") != "wait" {
		t.Fatalf("%+v", u)
	}
	a.do("PUT", "/system/engine-update", at(-18*time.Hour), 400, nil) // forgot to change the day
	if host("due") != "wait" {
		t.Fatal("a refused time must not count")
	}
	a.do("PUT", "/system/engine-update", m{"now": true}, 204, nil)
	if host("due") != "due" {
		t.Fatal("not due")
	}
	host("offer", "1.2.4") // a newer version needs a new decision
	if host("due") != "wait" {
		t.Fatal("due without a decision")
	}
	if _, err := e.panel.db.Exec(t.Context(), `UPDATE engine_update SET asked_at = now() - interval '1 hour'`); err != nil {
		t.Fatal(err)
	}
	if state().U.Waiting {
		t.Fatal("update.sh is gone")
	}
	host("done")
	if state().U != nil || host("due") != "none" || !strings.Contains(a.do("GET", "/audit", nil, 200, nil), "engine_update_scheduled") {
		t.Fatal("not finished or not recorded")
	}
	var key struct{ Key string }
	a.do("POST", "/api-keys", m{"name": "k"}, 201, &key)
	k := &client{env: e, http: http.DefaultClient, key: key.Key}
	k.do("GET", "/me", nil, 200, nil)
	pw, err := ResetPassword(t.Context(), e.panel.db.Config().ConnString(), "ADMIN@test.local")
	if err != nil {
		t.Fatal(err)
	}
	a.do("GET", "/me", nil, 401, nil)
	k.do("GET", "/me", nil, 401, nil)
	a.do("POST", "/login", m{"email": "admin@test.local", "password": pass}, 401, nil)
	a.do("POST", "/login", m{"email": "admin@test.local", "password": pw}, 200, nil)
	if _, err := ResetPassword(t.Context(), e.panel.db.Config().ConnString(), "x@test.local"); err == nil {
		t.Fatal("password of nobody")
	}
	if _, err := EngineUpdate(t.Context(), e.panel.db.Config().ConnString(), []string{"x"}); err == nil {
		t.Fatal("unknown command accepted")
	}
}
