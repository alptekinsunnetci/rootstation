package video

import (
	"embed"
	"html/template"
	"net/http"
	"strings"
	"unicode/utf8"

	"rootstation.com/broadcast-server/internal/videolink"
)

//go:embed web
var webFiles embed.FS

// The pages use hls.js, the icon and the basic style sheet of the radio pages,
// which the engine serves under /player-assets/.
var pages = template.Must(template.New("").Funcs(template.FuncMap{
	"host": func(u string) string {
		_, u, _ = strings.Cut(u, "://")
		u, _, _ = strings.Cut(u, "/")
		return strings.TrimPrefix(u, "www.")
	},
}).ParseFS(webFiles, "web/page.html", "web/embed.html", "web/player.html"))

const pageCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; " +
	"media-src 'self' blob:; connect-src 'self'; worker-src 'self' blob:; base-uri 'none'; form-action 'none'"

type texts struct {
	Lang                                                                      string
	Live, Off, Watching, Share, Copied, About, Links, Web, Ways, Direct, By   string
	Source, Play, Pause, Mute, Unmute, SoundOn, Volume, ToLive, Quality, Auto string
	Full, FullEnd, Small, OffNow, OffHint, Full2, Problem, Blocked            string
}

var english = texts{Lang: "en", Live: "Live", Off: "Off air", Watching: "watching", Share: "Share", Copied: "Address copied", About: "About the station", Links: "Links", Web: "Web site",
	Ways: "Other ways to watch", Direct: "Stream address for VLC and televisions (HLS)", By: "Broadcast with", Source: "source code",
	Play: "Play", Pause: "Pause", Mute: "Mute", Unmute: "Sound on", SoundOn: "Tap for sound", Volume: "Volume", ToLive: "Go to live", Quality: "Quality", Auto: "Automatic",
	Full: "Full screen", FullEnd: "Leave full screen", Small: "Picture in picture", OffNow: "Off air at the moment", OffHint: "The picture appears by itself as soon as the broadcast starts.",
	Full2: "All places are taken. Trying again …", Problem: "The connection is interrupted. Trying again …", Blocked: "The station has ended this connection."}

var turkish = texts{Lang: "tr", Live: "Canlı", Off: "Yayında değil", Watching: "izliyor", Share: "Paylaş", Copied: "Adres kopyalandı", About: "İstasyon hakkında", Links: "Bağlantılar", Web: "Web sitesi",
	Ways: "Başka izleme yolları", Direct: "VLC ve televizyonlar için yayın adresi (HLS)", By: "Yayın altyapısı:", Source: "kaynak kodu",
	Play: "Oynat", Pause: "Duraklat", Mute: "Sesi kapat", Unmute: "Sesi aç", SoundOn: "Ses için dokun", Volume: "Ses düzeyi", ToLive: "Canlıya dön", Quality: "Kalite", Auto: "Otomatik",
	Full: "Tam ekran", FullEnd: "Tam ekrandan çık", Small: "Küçük pencere", OffNow: "Yayın şu anda kapalı", OffHint: "Yayın başlayınca görüntü kendiliğinden gelir.",
	Full2: "Tüm yerler dolu. Yeniden deneniyor …", Problem: "Bağlantı kesildi. Yeniden deneniyor …", Blocked: "İstasyon bu bağlantıyı sonlandırdı."}

func textsFor(r *http.Request) texts {
	for l := range strings.SplitSeq(strings.ToLower(r.Header.Get("Accept-Language")), ",") {
		switch l = strings.TrimSpace(l); {
		case strings.HasPrefix(l, "tr"):
			return turkish
		case strings.HasPrefix(l, "en"):
			return english
		}
	}
	return english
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

func or(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func (s *Service) base(r *request) string {
	if d := s.snap.Load().TLS.StreamDomain; d != "" {
		return "https://" + d
	}
	if r.Header.Get(videolink.SecureHeader) != "" {
		return "https://" + r.Host
	}
	return "http://" + r.Host
}

func (s *Service) render(w http.ResponseWriter, r *request, st *station, name string) {
	c := st.cfg.Load()
	accent := or(c.Player.Accent, "#e0457b")
	initial := ""
	for _, x := range c.Name {
		initial = strings.ToUpper(string(x))
		break
	}
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", pageCSP)
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-cache")
	h.Set("Vary", "Accept-Language")
	pages.ExecuteTemplate(w, name, map[string]any{
		"T": textsFor(r.Request), "Station": c, "Base": s.base(r), "HasLogo": c.Player.Logo != "", "Low": c.Video.LowLatency, "Initial": initial,
		"Accent": template.CSS(accent), "AccentLight": isLight(accent), "Background": template.CSS(c.Player.Background), "Light": isLight(c.Player.Background),
		"SourceURL": s.cfg.SourceURL, "LongAbout": utf8.RuneCountInString(c.Page.About)+strings.Count(c.Page.About, "\n")*40 > 400,
	})
}

// page is the public page of the station; player is only the picture, for
// other web sites.
func (s *Service) page(w http.ResponseWriter, r *request, st *station) {
	if !st.cfg.Load().Page.Enabled {
		http.NotFound(w, r.Request)
		return
	}
	s.render(w, r, st, "page.html")
}

func (s *Service) player(w http.ResponseWriter, r *request, st *station) {
	s.render(w, r, st, "embed.html")
}
