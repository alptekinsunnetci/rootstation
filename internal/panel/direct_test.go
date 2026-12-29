package panel

import (
	"net/http/httptest"
	"testing"
)

// A panel open to other computers must not believe the address a visitor claims.
func TestForgedAddress(t *testing.T) {
	for bind, direct := range map[string]bool{
		"": false, "127.0.0.1:8080": false, "[::1]:8080": false,
		"0.0.0.0:8080": true, "203.0.113.5:8080": true, "8080": true,
	} {
		if directBind(bind) != direct {
			t.Errorf("directBind(%q) = %v", bind, !direct)
		}
		r := httptest.NewRequest("GET", "/", nil)
		r.RemoteAddr = "192.0.2.7:1234"
		r.Header.Set("X-Forwarded-For", "198.51.100.1")
		want := "198.51.100.1"
		if direct {
			want = "192.0.2.7"
		}
		c := &call{S: &Server{cfg: Config{Direct: directBind(bind)}}, R: r}
		if got := c.ip().String(); got != want {
			t.Errorf("bind %q: address %s, want %s", bind, got, want)
		}
	}
}
