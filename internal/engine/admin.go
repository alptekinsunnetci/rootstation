package engine

import (
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/stream"
)

// parseLegacyQuery reads a query without url.ParseQuery's strictness: titles
// may contain raw ";" or a broken "%", and bytes are not necessarily UTF-8.
func parseLegacyQuery(q string) map[string]string {
	out := map[string]string{}
	for part := range strings.SplitSeq(q, "&") {
		k, v, _ := strings.Cut(part, "=")
		if _, dup := out[k]; !dup {
			out[k] = unescapeLenient(v)
		}
	}
	return out
}

func unescapeLenient(s string) string {
	if u, err := url.QueryUnescape(s); err == nil {
		return u
	}
	hex := func(c byte) int { return strings.IndexByte("0123456789abcdef", c|0x20) }
	b := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '+':
			b = append(b, ' ')
		case s[i] == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]):
			b = append(b, byte(hex(s[i+1])<<4|hex(s[i+2])))
			i += 2
		default:
			b = append(b, s[i])
		}
	}
	return string(b)
}

func isHex(c byte) bool {
	return c >= '0' && c <= '9' || c >= 'a' && c <= 'f' || c >= 'A' && c <= 'F'
}

type iceResponse struct {
	XMLName xml.Name `xml:"iceresponse"`
	Message string   `xml:"message"`
	Return  int      `xml:"return"`
}

func writeIceResponse(w http.ResponseWriter, status int, msg string) {
	ok := 0
	if status == http.StatusOK {
		ok = 1
	}
	b, _ := xml.Marshal(iceResponse{Message: msg, Return: ok})
	w.Header().Set("Content-Type", "text/xml; charset=utf-8")
	w.WriteHeader(status)
	io.WriteString(w, xml.Header+string(b)+"\n")
}

// handleMetadata is Icecast's /admin/metadata.
func (e *Engine) handleMetadata(w *recorder, r *http.Request) {
	w.access.Service = events.ServiceMetadata
	raw := r.URL.RawQuery
	if r.Method == http.MethodPost {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<10))
		if err != nil {
			http.Error(w, "request too large", http.StatusRequestEntityTooLarge)
			return
		}
		raw += "&" + string(b)
	}
	q := parseLegacyQuery(raw)
	m := e.lookup(q["mount"])
	if m == nil {
		writeIceResponse(w, http.StatusNotFound, "Mount not found")
		return
	}
	w.access.Station, w.access.Mount = m.station.id, m.name
	if e.cfg.Edge {
		writeIceResponse(w, http.StatusForbidden, "This server only distributes streams")
		return
	}
	if !e.sourceAuth(w, r, m) {
		return
	}
	if q["mode"] != "" && q["mode"] != "updinfo" {
		writeIceResponse(w, http.StatusBadRequest, "Unknown mode")
		return
	}
	if m.Source() == nil {
		writeIceResponse(w, http.StatusBadRequest, "Source is not connected")
		return
	}
	charset := m.station.cfg.Load().MetadataCharset
	if c := q["charset"]; c != "" && !strings.EqualFold(c, "utf-8") && stream.KnownCharset(c) {
		charset = c
	}
	song, hasSong := q["song"]
	text := stream.DecodeText(song, charset)
	if !hasSong || text == "" {
		artist, title := stream.DecodeText(q["artist"], charset), stream.DecodeText(q["title"], charset)
		text = title
		if artist != "" && title != "" {
			text = artist + " - " + title
		} else if title == "" {
			text = artist
		}
	}
	m.SetTitle(stream.NewTitle(text, stream.DecodeText(q["url"], charset)))
	writeIceResponse(w, http.StatusOK, "Metadata update successful")
}

type iceSource struct {
	AudioInfo   string  `json:"audio_info"`
	Bitrate     int     `json:"bitrate"`
	Genre       string  `json:"genre"`
	Peak        int     `json:"listener_peak"`
	Listeners   int     `json:"listeners"`
	ListenURL   string  `json:"listenurl"`
	Description string  `json:"server_description"`
	Name        string  `json:"server_name"`
	Type        string  `json:"server_type"`
	URL         string  `json:"server_url"`
	Start       string  `json:"stream_start"`
	StartISO    string  `json:"stream_start_iso8601"`
	Title       string  `json:"title"`
	Dummy       *string `json:"dummy"`
}

const iceTime = "Mon, 02 Jan 2006 15:04:05 -0700"
const isoTime = "2006-01-02T15:04:05-0700"

// handleStatusJSON mimics Icecast's status-json.xsl.
func (e *Engine) handleStatusJSON(w *recorder, r *http.Request) {
	lim := e.snap.Load().Limits
	if lim.PublicStatus != nil && !*lim.PublicStatus {
		http.Error(w, "disabled", http.StatusForbidden)
		return
	}
	var list []*mount
	if q := r.URL.Query().Get("mount"); q != "" {
		if m := e.lookup(q); m != nil {
			list = append(list, m)
		}
	} else {
		list = *e.order.Load()
	}
	sources := []iceSource{}
	for _, m := range list {
		p := m.Program()
		if p == nil {
			continue
		}
		sc := m.station.cfg.Load()
		m.mu.Lock()
		info, n, peak := m.info, len(m.listeners)+m.hlsListeners+m.remote, max(m.peak, m.peakAll)
		m.mu.Unlock()
		if lim.StatusHidesListener {
			n, peak = 0, 0
		}
		start := info.Started
		if start.IsZero() {
			start = e.started
		}
		sources = append(sources, iceSource{
			AudioInfo: fmt.Sprintf("samplerate=%d;channels=%d", p.Format.SampleRate, p.Format.Channels),
			Bitrate:   bitrate(p), Genre: cmpOr(sc.Genre, info.Genre), Peak: peak, Listeners: n,
			ListenURL: e.publicURL() + m.path(), Description: cmpOr(sc.Description, info.Description),
			Name: cmpOr(sc.Name, info.Name), Type: p.ContentType, URL: cmpOr(sc.URL, info.URL),
			Start: start.Format(iceTime), StartISO: start.Format(isoTime), Title: m.Title().Text,
		})
	}
	stats := map[string]any{
		"admin": "", "host": e.cfg.Hostname, "location": "", "server_id": serverHeader + " " + Version,
		"server_start": e.started.Format(iceTime), "server_start_iso8601": e.started.Format(isoTime),
	}
	// Icecast sends an object, not a list, when there is exactly one source.
	switch len(sources) {
	case 0:
	case 1:
		stats["source"] = sources[0]
	default:
		stats["source"] = sources
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Date", time.Now().UTC().Format(http.TimeFormat))
	json.NewEncoder(w).Encode(map[string]any{"icestats": stats})
}
