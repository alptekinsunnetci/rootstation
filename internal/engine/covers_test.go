package engine

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
)

func TestSplitSong(t *testing.T) {
	for in, want := range map[string]string{
		"Tarkan - Kuzu Kuzu": "Tarkan|Kuzu Kuzu",
		"Fugees- Fu Gee La (Sly And Robbie Mix) (ESC Edit)": "Fugees|Fu Gee La",
		"Anderson.Paak - Come Down (SLY 'Melba' edit)":      "Anderson.Paak|Come Down",
		"A-ha – Take On Me [Remastered (2015)]":             "A-ha|Take On Me",
		"Jay-Z feat. Alicia Keys - Empire State - Radio":    "Jay-Z|Empire State",
		"Evening news": "|", " - ": "|", "(x) - (y)": "|", "": "|", "- Song": "|",
	} {
		if a, s := splitSong(in); a+"|"+s != want {
			t.Errorf("%q: %q, %q", in, a, s)
		}
	}
	if fold("ŞIMARIK  Don't Ağla!") != "simarik dont agla" || fold("İzel") != "izel" || fold("Kışkırtıcı") != "kiskirtici" {
		t.Error(fold("ŞIMARIK  Don't Ağla!"), fold("İzel"), fold("Kışkırtıcı"))
	}
	for in, want := range map[string]string{"Connie Diiamond,Dame D.O.L.L.A": "Connie Diiamond", "Simon & Garfunkel": "Simon", "Malcolm X": "Malcolm X"} {
		if got := firstArtist(in); got != want {
			t.Error(in, got)
		}
	}
}

func TestBestSong(t *testing.T) {
	songs := []foundSong{
		{"Queen Latifah", "Another One", "wrong"},
		{"Someone", "Another One Bites the Dust", "wrong artist"},
		{"Queen Tribute", "Another One Bites the Dust", "tribute"},
		{"Queen", "Another One Bites The Dust (Remastered 2011)", "right"},
	}
	if p := bestSong(songs, "QUEEN", "Another one bites the dust"); p != "right" {
		t.Error(p)
	}
	if p := bestSong(songs[:2], "Queen", "Another One Bites the Dust"); p != "" {
		t.Error("a different song must not be taken:", p)
	}
}

func TestCoverHost(t *testing.T) {
	for in, want := range map[string]bool{
		"https://cdn-images.dzcdn.net/a.jpg": true, "https://is1-ssl.mzstatic.com/a.jpg": true,
		"http://cdn-images.dzcdn.net/a.jpg": false, "https://dzcdn.net.evil.example/a": false, "https://evildzcdn.net/": false,
		"https://127.0.0.1/": false, "https://x.dzcdn.net:8443/": false, "https://x.dzcdn.net@evil.example/": false,
	} {
		u, _ := url.Parse(in)
		if coverHost(u) != want {
			t.Error(in)
		}
	}
}

const jpegHead = "\xff\xd8\xff\xe0\x00\x10JFIF\x00"

// musicService stands for Deezer and iTunes.
func musicService(t *testing.T, c *covers) (requests *atomic.Int32, down *atomic.Bool) {
	requests, down = new(atomic.Int32), new(atomic.Bool)
	var s *httptest.Server
	s = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		q := r.URL.Query()
		switch {
		case down.Load():
			http.Error(w, "busy", 503)
		case r.URL.Path == "/deezer" && strings.Contains(q.Get("q"), `artist:"Tarkan"`):
			fmt.Fprintf(w, `{"data":[{"title":"Kuzu Kuzu","artist":{"name":"Tarkan"},"album":{"cover_big":"%s/small.jpg"}}]}`, s.URL)
		case r.URL.Path == "/deezer" && strings.Contains(q.Get("q"), `artist:"Quota"`):
			fmt.Fprint(w, `{"error":{"code":4,"message":"Quota limit exceeded"}}`)
		case r.URL.Path == "/deezer":
			fmt.Fprint(w, `{"data":[]}`)
		case r.URL.Path == "/itunes" && strings.HasPrefix(q.Get("term"), "Sezen Aksu"):
			fmt.Fprintf(w, `{"results":[{"trackName":"Firuze","artistName":"Sezen Aksu","artworkUrl100":"%s/100x100bb.jpg"}]}`, s.URL)
		case r.URL.Path == "/itunes" && strings.HasPrefix(q.Get("term"), "Large"):
			fmt.Fprintf(w, `{"results":[{"trackName":"Song","artistName":"Large","artworkUrl100":"%s/large.jpg"}]}`, s.URL)
		case r.URL.Path == "/itunes" && strings.HasPrefix(q.Get("term"), "Page"):
			fmt.Fprintf(w, `{"results":[{"trackName":"Song","artistName":"Page","artworkUrl100":"%s/page.jpg"}]}`, s.URL)
		case r.URL.Path == "/itunes" && strings.HasPrefix(q.Get("term"), "Away"):
			fmt.Fprintf(w, `{"results":[{"trackName":"Song","artistName":"Away","artworkUrl100":"%s/away.jpg"}]}`, s.URL)
		case r.URL.Path == "/itunes":
			fmt.Fprint(w, `{"resultCount":0,"results":[]}`)
		case r.URL.Path == "/small.jpg", r.URL.Path == "/600x600bb.jpg":
			fmt.Fprint(w, jpegHead+r.URL.Path)
		case r.URL.Path == "/large.jpg":
			fmt.Fprint(w, jpegHead+strings.Repeat("x", coverSize))
		case r.URL.Path == "/page.jpg":
			fmt.Fprint(w, "<html><script>alert(1)</script>")
		case r.URL.Path == "/away.jpg":
			http.Redirect(w, r, "http://localhost:1/x.jpg", http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(s.Close)
	c.deezer, c.itunes, c.pause = s.URL+"/deezer", s.URL+"/itunes", 0
	c.allowed = func(u *url.URL) bool { return "http://"+u.Host == s.URL }
	return requests, down
}

func TestFindCover(t *testing.T) {
	t.Parallel()
	c := newCovers()
	requests, down := musicService(t, c)
	stop := make(chan struct{})
	defer close(stop)
	go c.run(stop)
	settled := func(song string) (string, time.Duration) {
		t.Helper()
		key := c.lookup(song)
		waitFor(t, song, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.waiting) == 0 })
		if key = c.lookup(song); key != "" {
			return key, 0
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		return "", time.Until(c.recent.Front().Value.(*cover).until)
	}
	k, _ := settled("Tarkan - Kuzu Kuzu (Radio Edit)")
	if x := c.get(k); x == nil || x.contentType != "image/jpeg" || !strings.HasSuffix(string(x.image), "/small.jpg") {
		t.Fatal("deezer", k)
	}
	n := requests.Load()
	if again := c.lookup("TARKAN - kuzu kuzu"); again != k || requests.Load() != n {
		t.Error("the same song must not be looked up again", again)
	}
	k, _ = settled("Sezen Aksu - Firuze")
	if x := c.get(k); x == nil || !strings.HasSuffix(string(x.image), "/600x600bb.jpg") {
		t.Fatal("itunes", k)
	}
	if k, wait := settled("Nobody - Nothing"); k != "" || wait < coverMissing-time.Minute {
		t.Error("missing cover", k, wait)
	}
	n = requests.Load()
	if settled("Nobody - Nothing"); requests.Load() != n {
		t.Error("a missing cover was looked up again")
	}
	for _, song := range []string{"Quota - Song", "Large - Song", "Page - Song", "Away - Song"} {
		if k, wait := settled(song); k != "" || wait > coverRetry {
			t.Error(song, k, wait)
		}
	}
	down.Store(true)
	if k, wait := settled("Tarkan - Dudu"); k != "" || wait > coverRetry {
		t.Error("service is down", k, wait)
	}
	if n = requests.Load(); c.lookup("Evening news") != "" || len(c.jobs) != 0 {
		t.Error("a text without an artist was looked up")
	}
}

func TestCoverMemory(t *testing.T) {
	c := newCovers()
	for i := range 200 {
		c.store(&cover{key: fmt.Sprint(i), image: make([]byte, coverSize), until: time.Now().Add(time.Hour)})
	}
	if c.size > coverBytes || c.get("199") == nil || c.get("0") != nil || c.recent.Len() != len(c.byKey) {
		t.Error(c.size, c.recent.Len())
	}
	for i := range coverEntries + 50 {
		c.store(&cover{key: fmt.Sprint("n", i)})
	}
	if c.recent.Len() != coverEntries || c.size != 0 || len(c.byKey) != coverEntries {
		t.Error(c.recent.Len(), c.size)
	}
	for i := range 500 { // nobody works on the queue; asking must never block
		c.lookup(fmt.Sprintf("a%d - b", i))
	}
}

func TestPageCover(t *testing.T) {
	t.Parallel()
	s := baseSnapshot()
	s.Stations[0].Page = config.Page{Enabled: true}
	e := startEngine(t, s, nil)
	musicService(t, e.covers) // nothing was looked up yet
	b := broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	defer b.stop()
	metadata(t, e, "mount=/radyo1/canli&mode=updinfo&song="+url.QueryEscape("Tarkan - Kuzu Kuzu"))
	playing := func() string { _, j, _ := get(t, "http://"+e.Addr()+"/radyo1/nowplaying.json"); return j }
	waitFor(t, "cover", func() bool { return strings.Contains(playing(), `"cover":"/radyo1/cover?k=`) })
	_, address, _ := strings.Cut(playing(), `"cover":"`)
	address, _, _ = strings.Cut(address, `"`)
	c, body, h := browse(t, e, address, "image/*", "tr")
	if c != 200 || h.Get("Content-Type") != "image/jpeg" || h.Get("X-Content-Type-Options") != "nosniff" || !strings.HasPrefix(body, jpegHead) {
		t.Fatal(c, h)
	}
	if c, _, _ := browse(t, e, "/radyo1/cover?k=0123", "image/*", "tr"); c != 404 {
		t.Error("unknown key", c)
	}
	if _, page, _ := browse(t, e, "/radyo1", "text/html", "tr"); !strings.Contains(page, "data-turn") {
		t.Error("the page must turn the cover")
	}
	s = baseSnapshot()
	s.Stations[0].Page = config.Page{Enabled: true, NoCovers: true}
	if err := s.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := e.Apply(s); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(playing(), "cover") {
		t.Error("covers are switched off")
	}
	if c, _, _ := browse(t, e, address, "image/*", "tr"); c != 404 {
		t.Error("cover of a station that wants none", c)
	}
	if _, page, _ := browse(t, e, "/radyo1", "text/html", "tr"); strings.Contains(page, "data-turn") {
		t.Error("nothing to turn")
	}
}
