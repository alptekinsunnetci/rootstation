package engine

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
)

func browse(t *testing.T, e *Engine, path, accept, lang string) (int, string, http.Header) {
	t.Helper()
	req, _ := http.NewRequest("GET", "http://"+e.Addr()+path, nil)
	req.Header.Set("Accept", accept)
	req.Header.Set("Accept-Language", lang)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(r.Body, 20000))
	return r.StatusCode, string(b), r.Header
}

func TestStationPage(t *testing.T) {
	t.Parallel()
	const html = "text/html,*/*;q=0.8"
	s := baseSnapshot()
	e := startEngine(t, s, nil)
	for _, p := range []string{"/radyo2", "/radyo2/listen.m3u", "/stations", "/radyo1"} {
		if c, _, _ := browse(t, e, p, html, "tr"); c != 404 {
			t.Error(p, "must stay hidden until it is switched on:", c)
		}
	}
	s = baseSnapshot()
	s.Directory = true
	s.Stations[0].Name = `Radyo <b>Bir</b>`
	s.Stations[0].Page = config.Page{Enabled: true, About: "Ege'den\nmüzik <script>alert(1)</script>", Links: []config.Link{{Label: "Instagram", URL: "https://www.instagram.com/x"}}}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := e.Apply(s); err != nil {
		t.Fatal(err)
	}
	c, page, h := browse(t, e, "/radyo1", html, "tr-TR,tr;q=0.9,en;q=0.8")
	if c != 200 || !strings.Contains(page, `lang="tr"`) || !strings.Contains(page, "Son çalanlar") || !strings.Contains(page, "instagram.com<") {
		t.Fatal(c, page)
	}
	if strings.Contains(page, "<script>alert") || strings.Contains(page, "<b>Bir") || !strings.Contains(h.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Fatal("texts of the station must not become HTML", h)
	}
	if h.Get("Set-Cookie") != "" {
		t.Error("cookie")
	}
	if _, page, _ = browse(t, e, "/RADYO1/", html, "de,en-GB;q=0.8"); !strings.Contains(page, "Recently played") {
		t.Error(page)
	}
	if c, list, _ := browse(t, e, "/stations", html, "en"); c != 200 || !strings.Contains(list, `href="/radyo1"`) || strings.Contains(list, "radyo2") {
		t.Error(c, list)
	}
	if c, _, _ := browse(t, e, "/radyo2", html, "tr"); c != 404 {
		t.Error("the page of another station", c)
	}

	// The same address is the stream for a player, because it is also a short name of the mount.
	b := broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	req, _ := http.NewRequest("GET", "http://"+e.Addr()+"/radyo1", nil)
	r, err := http.DefaultClient.Do(req)
	if err != nil || r.Header.Get("Content-Type") != "audio/mpeg" {
		t.Fatal(err, r)
	}
	r.Body.Close()
	if c, m3u, _ := browse(t, e, "/radyo1/listen.m3u", html, "tr"); c != 200 || !strings.HasSuffix(m3u, "/radyo1/canli\n") {
		t.Error(c, m3u)
	}
	for _, song := range []string{"Bir", "İki", "Üç"} {
		metadata(t, e, "mount=/radyo1/canli&mode=updinfo&song="+song)
		waitFor(t, song, func() bool {
			_, j, _ := get(t, "http://"+e.Addr()+"/radyo1/nowplaying.json")
			return strings.Contains(j, `"title":"`+song)
		})
		m := e.lookup("/radyo1")
		waitFor(t, "song noted", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.song.title != nil && m.song.title.Text == song })
	}
	_, j, _ := get(t, "http://"+e.Addr()+"/radyo1/nowplaying.json")
	if i, k := strings.Index(j, `{"title":"İki"`), strings.Index(j, `{"title":"Bir"`); i < 0 || k < i || !strings.Contains(j, `"since"`) {
		t.Error("recent songs", j)
	}
	b.stop()
}

func TestPageValidation(t *testing.T) {
	for _, l := range []config.Link{{Label: "x", URL: "javascript:alert(1)"}, {Label: "x", URL: "ftp://a"}, {Label: " ", URL: "https://a.example"}, {Label: "x", URL: "https://"}} {
		s := baseSnapshot()
		s.Stations[0].Page.Links = []config.Link{l}
		if s.Validate() == nil {
			t.Error("accepted", l)
		}
	}
}
