package engine

import (
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"rootstation.com/broadcast-server/internal/stream"
)

//go:embed web
var webFiles embed.FS

var playerPage = template.Must(template.ParseFS(webFiles, "web/player.html"))

const playerCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self'; " +
	"media-src 'self' data: blob:%s; connect-src 'self'%s; worker-src 'self' blob:; manifest-src 'self'; base-uri 'none'; form-action 'none'"

// routePlayer handles /{station}/player, its assets, logo and now-playing data.
func (e *Engine) routePlayer(w *recorder, r *http.Request) bool {
	if name, ok := strings.CutPrefix(r.URL.Path, "/player-assets/"); ok {
		w.Header().Set("Cache-Control", "public, max-age=3600")
		http.ServeFileFS(w, r, webFiles, "web/"+filepath.Base(name))
		return true
	}
	station, page, ok := strings.Cut(strings.TrimPrefix(strings.ToLower(r.URL.Path), "/"), "/")
	if !ok || page == "" { // the station's own page
		if m := e.lookup(station); m != nil && !strings.Contains(r.Header.Get("Accept"), "text/html") {
			return false // a player that opens the short address of a stream
		}
		page = "page"
	} else if !slices.Contains(stationFiles, page) {
		return false
	}
	var mounts []*mount
	for _, m := range *e.order.Load() {
		if m.station.id == station {
			mounts = append(mounts, m)
		}
	}
	if len(mounts) == 0 {
		return false
	}
	sc := mounts[0].station.cfg.Load()
	main := mounts[0]
	for _, m := range mounts {
		if m.name == sc.Player.Mount {
			main = m
		}
	}
	if page == "cover" && (!sc.Page.Enabled || sc.Page.NoCovers || !r.URL.Query().Has("k")) { // may also be the name of a mount
		return false
	}
	if !sc.Page.Enabled && (page == "page" || page == "listen.m3u" || page == "manifest.webmanifest") {
		return false
	}
	w.access.Station = station
	h := w.Header()
	switch page {
	case "logo":
		e.serveLogo(w, r, sc.Player.Logo)
	case "cover":
		e.serveCover(w, r)
	case "nowplaying.json":
		h.Set("Cache-Control", "public, max-age=5")
		type np struct {
			Station  string `json:"station"`
			Name     string `json:"name"`
			Online   bool   `json:"online"`
			Live     bool   `json:"live"`
			Playing  bool   `json:"playing"` // audio arrives right now
			Title    string `json:"title"`
			Codec    string `json:"codec,omitempty"`
			Bitrate  int    `json:"bitrate_kbps,omitempty"`
			Stream   string `json:"stream"`
			HLS      string `json:"hls,omitempty"`
			Listener *int   `json:"listeners,omitempty"`

			// Only when the station has a public page.
			Since  *time.Time   `json:"since,omitempty"`
			Recent []playedSong `json:"recent,omitempty"`
			Cover  string       `json:"cover,omitempty"` // of the current song, on this server
		}
		s, p := e.mountStatus(main), main.Program()
		out := np{Station: station, Name: sc.Name, Online: s.State != "idle", Live: s.State == "live", Playing: p != nil && p.Ring.Quiet() < 3*time.Second, Title: s.Title,
			Codec: s.Codec, Bitrate: s.Bitrate, Stream: main.path()}
		if !sc.DisableHLS {
			out.HLS = main.path() + "/hls.m3u8"
		}
		if !e.snap.Load().Limits.StatusHidesListener {
			n := main.totalListeners()
			out.Listener = &n
		}
		if sc.Page.Enabled {
			main.mu.Lock()
			if t := main.song.start.UTC().Truncate(time.Second); out.Live && out.Title != "" && main.song.title != nil {
				out.Since = &t
			}
			out.Recent = main.recent
			main.mu.Unlock()
			if out.Live && !sc.Page.NoCovers {
				if k := e.covers.lookup(out.Title); k != "" {
					out.Cover = "/" + station + "/cover?k=" + k
				}
			}
		}
		writeJSON(w, http.StatusOK, out)
	case "page":
		e.stationPage(w, r, sc, main)
	case "listen.m3u":
		h.Set("Content-Type", "audio/x-mpegurl; charset=utf-8")
		h.Set("Content-Disposition", `attachment; filename="`+station+`.m3u"`)
		fmt.Fprintf(w, "#EXTM3U\n#EXTINF:-1,%s\n%s%s\n", stream.CleanText(sc.Name, 200), e.publicURL(), main.path())
	case "manifest.webmanifest":
		h.Set("Content-Type", "application/manifest+json")
		m := map[string]any{"name": sc.Name, "short_name": sc.Name, "start_url": "/" + station, "scope": "/" + station, "display": "standalone",
			"background_color": cmpOr(sc.Player.Background, "#16181d"), "theme_color": cmpOr(sc.Player.Background, "#16181d")}
		if sc.Player.Logo != "" {
			m["icons"] = []map[string]string{{"src": "/" + station + "/logo", "sizes": "any"}}
		}
		json.NewEncoder(w).Encode(m)
	case "player":
		h.Set("Content-Type", "text/html; charset=utf-8")
		edges := e.playerPolicy(h)
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cache-Control", "no-cache")
		playerPage.Execute(w, map[string]any{
			"Station": sc, "Stream": main.path(), "Type": playType(main), "HLS": !sc.DisableHLS, "Servers": edges != "", "HasLogo": sc.Player.Logo != "",
			"Accent": template.CSS(cmpOr(sc.Player.Accent, "#e0457b")), "Background": template.CSS(cmpOr(sc.Player.Background, "#16181d")),
			"Light": isLight(sc.Player.Background), "AccentLight": isLight(cmpOr(sc.Player.Accent, "#e0457b")),
		})
	}
	return true
}

var stationFiles = []string{"player", "logo", "cover", "nowplaying.json", "listen.m3u", "manifest.webmanifest"}

// playerPolicy lets a page load audio from this server and its edges, and
// nothing else. It returns the edges.
func (e *Engine) playerPolicy(h http.Header) (edges string) {
	for _, x := range e.snap.Load().Cluster.Edges {
		edges += " " + x.URL // validated, contains no separators
	}
	h.Set("Content-Security-Policy", fmt.Sprintf(playerCSP, edges, edges))
	return edges
}

// isLight tells whether dark text reads better on a #rrggbb colour.
func isLight(c string) bool {
	if len(c) != 7 {
		return false
	}
	v := func(i int) int {
		return strings.IndexByte("0123456789abcdef", c[i])*16 + strings.IndexByte("0123456789abcdef", c[i+1])
	}
	return v(1)*299+v(3)*587+v(5)*114 > 150*1000
}

func (e *Engine) serveLogo(w *recorder, r *http.Request, rel string) {
	if rel == "" || !filepath.IsLocal(rel) {
		http.Error(w, "no logo", http.StatusNotFound)
		return
	}
	f, err := os.Open(filepath.Join(e.cfg.FallbackDir, rel))
	if err != nil {
		http.Error(w, "no logo", http.StatusNotFound)
		return
	}
	defer f.Close()
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	ct := http.DetectContentType(head[:n])
	if !isPicture(ct) {
		http.Error(w, "no logo", http.StatusNotFound)
		return
	}
	mod := time.Time{}
	if st, err := f.Stat(); err == nil {
		mod = st.ModTime()
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "public, max-age=300")
	http.ServeContent(w, r, "", mod, f)
}
