package engine

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"rootstation.com/broadcast-server/internal/config"
)

func TestHomePage(t *testing.T) {
	t.Parallel()
	s := baseSnapshot()
	e := startEngine(t, s, nil)
	home := func() (string, string) {
		r, err := http.Get("http://" + e.addrs[0].String() + "/")
		if err != nil {
			t.Fatal(err)
		}
		defer r.Body.Close()
		b, _ := io.ReadAll(r.Body)
		return r.Header.Get("Content-Type"), string(b)
	}
	if kind, body := home(); kind != "text/plain; charset=utf-8" || !strings.Contains(body, "Community License") {
		t.Fatal(kind, body)
	}
	// A change shows at once, without a restart.
	const page = "<!doctype html><h1>Çalıyor: ışık</h1><script>let a = 1</script>"
	s = baseSnapshot()
	s.HomePage = page
	if err := e.Apply(s); err != nil {
		t.Fatal(err)
	}
	if kind, body := home(); kind != "text/html; charset=utf-8" || body != page {
		t.Fatal(kind, body)
	}
	s = baseSnapshot()
	s.HomePage = strings.Repeat("x", config.MaxHomePage+1)
	if s.Validate() == nil {
		t.Fatal("a page that is too large was accepted")
	}
}
