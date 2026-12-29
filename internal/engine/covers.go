package engine

import (
	"bytes"
	"container/list"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"golang.org/x/text/unicode/norm"
)

// Song covers for the public pages. This server looks them up and hands them
// out itself, so that no address of a listener reaches a music service. Only
// titles that are on air are looked up; a request never waits for it.

const (
	coverBytes   = 32 << 20 // all pictures together
	coverEntries = 4000     // with the songs that have none
	coverSize    = 600 << 10
	coverFound   = 7 * 24 * time.Hour
	coverMissing = 24 * time.Hour
	coverRetry   = 5 * time.Minute // after a failure of the service
)

type cover struct {
	key         string
	image       []byte // nil: none was found
	contentType string
	until       time.Time
}

type coverJob struct{ key, artist, title string }

type covers struct {
	mu      sync.Mutex
	byKey   map[string]*list.Element
	recent  list.List // of *cover, last used first
	size    int
	waiting map[string]bool

	jobs    chan coverJob
	client  *http.Client
	deezer  string
	itunes  string
	allowed func(*url.URL) bool // where pictures may come from
	pause   time.Duration       // between two songs
}

func newCovers() *covers {
	c := &covers{byKey: map[string]*list.Element{}, waiting: map[string]bool{}, jobs: make(chan coverJob, 64),
		deezer: "https://api.deezer.com/search", itunes: "https://itunes.apple.com/search", allowed: coverHost, pause: time.Second}
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxConnsPerHost, t.MaxResponseHeaderBytes = 2, 32<<10
	c.client = &http.Client{Transport: t, Timeout: 10 * time.Second, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		if len(via) > 3 || !c.allowed(r.URL) {
			return errors.New("redirect to another place")
		}
		return nil
	}}
	return c
}

func coverHost(u *url.URL) bool {
	h := strings.ToLower(u.Host)
	return u.Scheme == "https" && (strings.HasSuffix(h, ".dzcdn.net") || strings.HasSuffix(h, ".mzstatic.com"))
}

// lookup returns the key of the song's cover, or "" while there is none.
func (c *covers) lookup(text string) string {
	artist, title := splitSong(text)
	if artist == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(fold(artist) + "\x00" + fold(title)))
	key := hex.EncodeToString(sum[:12])
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.byKey[key]; el != nil {
		x := el.Value.(*cover)
		if time.Now().Before(x.until) {
			c.recent.MoveToFront(el)
			if x.image == nil {
				return ""
			}
			return key
		}
	}
	if !c.waiting[key] {
		select {
		case c.jobs <- coverJob{key, artist, title}:
			c.waiting[key] = true
		default: // many at once, a later request asks again
		}
	}
	return ""
}

func (c *covers) get(key string) *cover {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el := c.byKey[key]; el != nil && el.Value.(*cover).image != nil {
		return el.Value.(*cover)
	}
	return nil
}

func (c *covers) store(x *cover) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.waiting, x.key)
	if el := c.byKey[x.key]; el != nil {
		c.drop(el)
	}
	c.byKey[x.key] = c.recent.PushFront(x)
	c.size += len(x.image)
	for c.size > coverBytes || c.recent.Len() > coverEntries {
		c.drop(c.recent.Back())
	}
}

func (c *covers) drop(el *list.Element) {
	x := c.recent.Remove(el).(*cover)
	c.size -= len(x.image)
	delete(c.byKey, x.key)
}

// run looks up one song after the other, slowly enough for the services.
func (c *covers) run(stop <-chan struct{}) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { <-stop; cancel() }()
	for {
		select {
		case <-ctx.Done():
			return
		case j := <-c.jobs:
			x, err := c.find(ctx, j)
			if err != nil {
				slog.Debug("song cover", "err", err)
			}
			x.key = j.key
			c.store(x)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.pause):
		}
	}
}

// find always returns an entry to store, also after an error.
func (c *covers) find(ctx context.Context, j coverJob) (*cover, error) {
	artists := []string{j.artist}
	if first := firstArtist(j.artist); first != j.artist {
		artists = append(artists, first)
	}
	var errs error
	for _, search := range []func(context.Context, string, string) ([]foundSong, error){c.searchDeezer, c.searchITunes} {
		for _, artist := range artists {
			songs, err := search(ctx, artist, j.title)
			if err != nil {
				errs = errors.Join(errs, err)
				break
			}
			picture := bestSong(songs, artist, j.title)
			if picture == "" {
				continue
			}
			image, ct, err := c.download(ctx, picture)
			if err != nil {
				errs = errors.Join(errs, err)
				break
			}
			return &cover{image: image, contentType: ct, until: time.Now().Add(coverFound)}, nil
		}
	}
	if errs != nil {
		return &cover{until: time.Now().Add(coverRetry)}, errs
	}
	return &cover{until: time.Now().Add(coverMissing)}, nil
}

type foundSong struct{ artist, title, picture string }

func (c *covers) searchDeezer(ctx context.Context, artist, title string) ([]foundSong, error) {
	var out struct {
		Error json.RawMessage `json:"error"`
		Data  []struct {
			Title  string `json:"title"`
			Artist struct {
				Name string `json:"name"`
			} `json:"artist"`
			Album struct {
				Cover string `json:"cover_big"`
			} `json:"album"`
		} `json:"data"`
	}
	plain := strings.NewReplacer(`"`, " ", `\`, " ")
	q := fmt.Sprintf(`artist:"%s" track:"%s"`, plain.Replace(artist), plain.Replace(title))
	if err := c.search(ctx, c.deezer, url.Values{"q": {q}, "limit": {"10"}}, &out); err != nil {
		return nil, err
	}
	if len(out.Error) > 0 { // comes with status 200
		return nil, errors.New("deezer refused the search")
	}
	var list []foundSong
	for _, d := range out.Data {
		if !strings.Contains(d.Album.Cover, "/cover//") { // an album without a picture
			list = append(list, foundSong{d.Artist.Name, d.Title, d.Album.Cover})
		}
	}
	return list, nil
}

func (c *covers) searchITunes(ctx context.Context, artist, title string) ([]foundSong, error) {
	var out struct {
		Results []struct {
			Artist  string `json:"artistName"`
			Title   string `json:"trackName"`
			Picture string `json:"artworkUrl100"`
		} `json:"results"`
	}
	if err := c.search(ctx, c.itunes, url.Values{"term": {artist + " " + title}, "entity": {"song"}, "country": {"TR"}, "limit": {"10"}}, &out); err != nil {
		return nil, err
	}
	var list []foundSong
	for _, r := range out.Results {
		list = append(list, foundSong{r.Artist, r.Title, strings.Replace(r.Picture, "/100x100bb", "/600x600bb", 1)})
	}
	return list, nil
}

func (c *covers) search(ctx context.Context, base string, q url.Values, out any) error {
	b, err := c.fetch(ctx, base+"?"+q.Encode(), 1<<20)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func (c *covers) download(ctx context.Context, address string) ([]byte, string, error) {
	u, err := url.Parse(address)
	if err != nil || !c.allowed(u) {
		return nil, "", errors.New("picture in an unexpected place")
	}
	b, err := c.fetch(ctx, address, coverSize)
	if err != nil {
		return nil, "", err
	}
	ct := http.DetectContentType(b)
	if !isPicture(ct) {
		return nil, "", fmt.Errorf("picture is %s", ct)
	}
	return b, ct, nil
}

func (c *covers) fetch(ctx context.Context, address string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "radio-cover/1.0")
	r, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: status %d", req.URL.Host, r.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err == nil && int64(len(b)) > limit {
		err = errors.New("answer is too large")
	}
	return b, err
}

var (
	songDash   = regexp.MustCompile(`\s+[-–—]\s+|[-–—]\s+|\s+[-–—]`)
	brackets   = regexp.MustCompile(`\([^()]*\)|\[[^\[\]]*\]|\{[^{}]*\}`)
	guests     = regexp.MustCompile(`(?i)\s+(feat|ft|featuring)\b.*$`)
	artistNext = regexp.MustCompile(`(?i)\s*[,;&]\s*|\s+(x|vs\.?|and|ve|with)\s+`)
)

// splitSong reads "Artist - Title (Some Edit)". Without an artist nothing can
// be found reliably, then both are empty.
func splitSong(text string) (artist, title string) {
	cut := songDash.FindStringIndex(text)
	if cut == nil {
		return "", ""
	}
	artist, title = tidy(text[:cut[0]]), tidy(text[cut[1]:])
	if more := songDash.FindStringIndex(title); more != nil && more[0] > 0 { // "Title - Radio Edit"
		title = title[:more[0]]
	}
	if fold(artist) == "" || fold(title) == "" {
		return "", ""
	}
	return artist, title
}

func tidy(s string) string {
	for { // brackets may be nested
		next := brackets.ReplaceAllString(s, " ")
		if next == s {
			break
		}
		s = next
	}
	return strings.Join(strings.Fields(guests.ReplaceAllString(s, "")), " ")
}

func firstArtist(s string) string {
	if cut := artistNext.FindStringIndex(s); cut != nil && cut[0] > 0 {
		return s[:cut[0]]
	}
	return s
}

// fold reduces a name to lower-case words without accents and signs.
func fold(s string) string {
	var b strings.Builder
	for _, r := range norm.NFKD.String(strings.ToLower(s)) {
		switch {
		case r == 'ı':
			b.WriteByte('i')
		case r == 'ø':
			b.WriteByte('o')
		case r == 'ß':
			b.WriteString("ss")
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			b.WriteRune(r)
		case unicode.Is(unicode.Mn, r) || r == '\'' || r == '’': // accents, "Don't"
		default:
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// bestSong returns the picture of the result that is this song, or "". Search
// results also contain other songs, and a wrong cover is worse than none.
func bestSong(songs []foundSong, artist, title string) (picture string) {
	joined := func(s string) string { return strings.ReplaceAll(s, " ", "") }
	within := func(a, b string) bool { return strings.Contains(" "+a+" ", " "+b+" ") }
	starts := func(a, b string) bool { return strings.HasPrefix(a+" ", b+" ") }
	artist, title = fold(artist), fold(title)
	best := 2
	for _, s := range songs {
		a, t, score := fold(s.artist), fold(tidy(s.title)), 0
		if a == "" || t == "" || s.picture == "" {
			continue
		}
		switch {
		case joined(a) == joined(artist):
			score = 3
		case within(a, artist) || within(artist, a):
			score = 1
		default:
			continue
		}
		switch {
		case joined(t) == joined(title):
			score += 2
		case starts(t, title) || starts(title, t):
			score++
		default:
			continue
		}
		if score > best {
			best, picture = score, s.picture
		}
	}
	return picture
}

func isPicture(contentType string) bool { // never SVG or HTML
	return contentType == "image/png" || contentType == "image/jpeg" || contentType == "image/webp"
}

func (e *Engine) serveCover(w http.ResponseWriter, r *http.Request) {
	x := e.covers.get(r.URL.Query().Get("k"))
	if x == nil {
		http.Error(w, "no cover", http.StatusNotFound)
		return
	}
	h := w.Header()
	h.Set("Content-Type", x.contentType)
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "public, max-age=86400")
	h.Set("ETag", `"`+x.key+`"`)
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(x.image))
}
