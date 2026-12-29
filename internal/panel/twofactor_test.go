package panel

import (
	"bytes"
	"encoding/base64"
	"image/png"
	"strings"
	"testing"
	"time"
)

func TestRequiredSecondFactor(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	a := e.setup()
	a.do("POST", "/stations", m{"id": "benim", "name": "Benim"}, 201, nil)
	a.do("POST", "/users", m{"email": "sahip@test.local", "role": "owner", "password": pass, "stations": []string{"benim"}}, 201, nil)
	login := m{"email": "sahip@test.local", "password": pass}
	o, other := e.client(), e.client()
	o.do("POST", "/login", login, 200, nil)
	other.do("POST", "/login", login, 200, nil)
	var key struct{ Key string }
	o.do("POST", "/api-keys", m{"name": "x"}, 201, &key)
	k := e.client()
	k.key = key.Key

	a.do("PUT", "/settings/accounts", m{"value": m{"two_factor": "some"}}, 400, nil)
	a.do("PUT", "/settings/accounts", m{"value": m{"two_factor": "admins"}}, 204, nil)
	o.do("GET", "/stations", nil, 200, nil) // not for owners
	a.do("GET", "/users", nil, 403, nil)    // but for the administrator who chose it

	enable := func(c *client) (codes []string) {
		t.Helper()
		var s struct{ Secret, URI, QR string }
		c.do("POST", "/me/totp", nil, 200, &s)
		if !strings.HasPrefix(s.URI, "otpauth://totp/") || !strings.Contains(s.URI, s.Secret) {
			t.Fatal(s.URI)
		}
		checkQR(t, s.QR)
		code, _ := totpCode(strings.ToLower(s.Secret), time.Now().Unix()/totpStep)
		var r struct {
			Codes []string `json:"recovery_codes"`
		}
		c.do("PUT", "/me/totp", m{"code": code}, 200, &r)
		return r.Codes
	}
	enable(a)
	a.do("PUT", "/settings/accounts", m{"value": m{"two_factor": "all"}}, 204, nil)

	// Everything but setting it up is refused, on every path.
	for _, r := range [][2]string{{"GET", "/stations"}, {"GET", "/stations/benim"}, {"GET", "/overview"}, {"PUT", "/me/password"}, {"POST", "/api-keys"}, {"GET", "/api-keys"},
		{"DELETE", "/me/totp"}, {"POST", "/me/recovery-codes"}, {"GET", "/users"}, {"PUT", "/settings/accounts"}} {
		if b := o.do(r[0], r[1], m{}, 403, nil); !strings.Contains(b, "totp_setup") {
			t.Error(r, b)
		}
	}
	k.do("GET", "/stations/benim", nil, 200, nil) // a program has no phone
	k.do("PUT", "/settings/accounts", m{"value": m{"two_factor": ""}}, 403, nil)
	var u user
	if o.do("GET", "/me", nil, 200, &u); !u.MustTOTP || u.TOTP {
		t.Fatalf("%+v", u)
	}
	codes := enable(o)
	o.do("GET", "/stations/benim", nil, 200, nil)
	other.do("GET", "/me", nil, 401, nil) // was opened with the password alone
	if b := o.do("DELETE", "/me/totp", m{"password": pass}, 409, nil); !strings.Contains(b, "totp_forced") {
		t.Fatal(b)
	}

	// New recovery codes replace the old ones.
	o.do("POST", "/me/recovery-codes", m{"password": "yanlis-sifre"}, 403, nil)
	var r struct {
		Codes []string `json:"recovery_codes"`
	}
	o.do("POST", "/me/recovery-codes", m{"password": pass}, 200, &r)
	n := e.client()
	login["code"] = codes[0]
	n.do("POST", "/login", login, 401, nil)
	login["code"] = r.Codes[0]
	n.do("POST", "/login", login, 200, &u)
	if n.do("GET", "/me", nil, 200, &u); u.RecoveryLeft != 7 {
		t.Error("codes left:", u.RecoveryLeft)
	}

	a.do("PUT", "/settings/accounts", m{"value": m{"two_factor": ""}}, 204, nil)
	o.do("DELETE", "/me/totp", m{"password": pass}, 204, nil)
	if b := o.do("POST", "/me/recovery-codes", m{"password": pass}, 409, nil); !strings.Contains(b, "totp_needed") {
		t.Fatal(b)
	}
	o.do("GET", "/stations", nil, 200, nil)
}

// checkQR makes sure that the code fills the picture: a camera cannot read a tiny one.
func checkQR(t *testing.T, uri string) {
	t.Helper()
	b, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(uri, "data:image/png;base64,"))
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	size, last := img.Bounds().Dx(), 0
	for y := range size {
		for x := range size {
			if r, _, _, _ := img.At(x, y).RGBA(); r < 0x8000 {
				last = max(last, x, y)
			}
		}
	}
	if size < 200 || last < size*8/10 {
		t.Fatalf("the code ends at %d of %d pixels", last, size)
	}
}
