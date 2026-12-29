package engine

import (
	"html/template"
	"net/http"
	"slices"
	"strings"
	"unicode/utf8"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/stream"
)

// The public page of a station at /{station}, and the list of these pages at
// /stations. Like the player they use no cookies and no files of
// others; song covers come from this server too, see covers.go.

var pageTemplates = template.Must(template.New("").Funcs(template.FuncMap{
	"host": func(u string) string {
		_, u, _ = strings.Cut(u, "://")
		u, _, _ = strings.Cut(u, "/")
		return strings.TrimPrefix(u, "www.")
	},
}).ParseFS(webFiles, "web/page.html", "web/stations.html"))

// playType tells a browser what it would have to play, or "" while nobody knows.
func playType(m *mount) string {
	p := m.Program()
	if p == nil {
		return ""
	}
	switch c := p.Format.Codec; c {
	case audio.OggFLAC:
		return `audio/ogg; codecs="flac"`
	case audio.Vorbis, audio.Opus:
		return `audio/ogg; codecs="` + c.String() + `"`
	default:
		return c.ContentType()
	}
}

type pageTexts struct {
	Lang                                                          string
	Live, Off, Play, Volume, Share, Copied, Timer, TimerOff, Min  string
	Recent, RecentEmpty, About, Links, Web, Ways, Direct, App, By string
	Stations, StationsEmpty, Licence, Source, Listeners           string
}

var pageEnglish = pageTexts{Lang: "en", Live: "Live", Off: "Off air", Play: "Play", Volume: "Volume", Share: "Share", Copied: "Address copied",
	Timer: "Sleep timer", TimerOff: "Off", Min: "min", Recent: "Recently played", RecentEmpty: "The songs appear here as they are played.", About: "About the station",
	Links: "Links", Web: "Web site", Ways: "Other ways to listen", Direct: "Stream address", App: "Open in an app such as VLC", By: "Broadcast with",
	Stations: "Stations", StationsEmpty: "No station has a public page yet.", Licence: "licence", Source: "source code", Listeners: "listening"}

var pageTurkish = pageTexts{Lang: "tr", Live: "Canlı", Off: "Yayında değil", Play: "Oynat", Volume: "Ses düzeyi", Share: "Paylaş", Copied: "Adres kopyalandı",
	Timer: "Uyku zamanlayıcı", TimerOff: "Kapalı", Min: "dk", Recent: "Son çalanlar", RecentEmpty: "Şarkılar çalındıkça burada görünür.", About: "İstasyon hakkında",
	Links: "Bağlantılar", Web: "Web sitesi", Ways: "Başka dinleme yolları", Direct: "Yayın adresi", App: "VLC gibi bir uygulamada aç", By: "Yayın altyapısı:",
	Stations: "İstasyonlar", StationsEmpty: "Henüz herkese açık sayfası olan istasyon yok.", Licence: "lisans", Source: "kaynak kodu", Listeners: "dinliyor"}

// texts chooses the language that comes first in the browser's list.
func texts(r *http.Request) pageTexts {
	for l := range strings.SplitSeq(strings.ToLower(r.Header.Get("Accept-Language")), ",") {
		switch l = strings.TrimSpace(l); {
		case strings.HasPrefix(l, "tr"):
			return pageTurkish
		case strings.HasPrefix(l, "en"):
			return pageEnglish
		}
	}
	return pageEnglish
}

func (e *Engine) pageHeaders(w http.ResponseWriter) (edges string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")
	h.Set("Vary", "Accept, Accept-Language")
	return e.playerPolicy(h)
}

func (e *Engine) stationPage(w http.ResponseWriter, r *http.Request, sc *config.Station, main *mount) {
	edges := e.pageHeaders(w)
	accent := cmpOr(sc.Player.Accent, "#e0457b")
	pageTemplates.ExecuteTemplate(w, "page.html", map[string]any{
		"T": texts(r), "Station": sc, "Base": e.publicURL(), "Stream": main.path(), "Type": playType(main), "HLS": !sc.DisableHLS, "Servers": edges != "",
		"HasLogo": sc.Player.Logo != "", "Accent": template.CSS(accent), "AccentLight": isLight(accent),
		"Background": template.CSS(sc.Player.Background), "Light": isLight(sc.Player.Background), "SourceURL": e.cfg.SourceURL,
		"Title": main.Title().Text, "Initial": initial(sc.Name),
		"LongAbout": utf8.RuneCountInString(sc.Page.About)+strings.Count(sc.Page.About, "\n")*40 > 400,
	})
}

func initial(name string) string {
	for _, r := range name {
		return strings.ToUpper(string(r))
	}
	return ""
}

type directoryEntry struct {
	*config.Station
	Live    bool
	Title   string
	HasLogo bool
	Initial string
	Accent  template.CSS
}

// directory lists the stations that have a public page.
func (e *Engine) directory(w http.ResponseWriter, r *http.Request) {
	var list []directoryEntry
	seen := map[string]bool{}
	for _, m := range *e.order.Load() {
		sc := m.station.cfg.Load()
		if !sc.Page.Enabled || seen[sc.ID] || sc.Player.Mount != "" && sc.Player.Mount != m.name {
			continue
		}
		seen[sc.ID] = true
		d := directoryEntry{Station: sc, Live: m.State() == stream.Live, HasLogo: sc.Player.Logo != "", Initial: initial(sc.Name), Accent: template.CSS(cmpOr(sc.Player.Accent, "#e0457b"))}
		if d.Live {
			d.Title = m.Title().Text
		}
		list = append(list, d)
	}
	list = append(list, e.videoEntries(r)...)
	slices.SortStableFunc(list, func(a, b directoryEntry) int { return strings.Compare(a.ID, b.ID) })
	e.pageHeaders(w)
	pageTemplates.ExecuteTemplate(w, "stations.html", map[string]any{"T": texts(r), "List": list, "Base": e.publicURL(), "SourceURL": e.cfg.SourceURL})
}
