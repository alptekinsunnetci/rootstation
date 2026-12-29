package stream

import (
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/encoding/charmap"
)

const (
	maxTitleBytes = 1024
	icyMaxBlocks  = 255
)

// Title is the song information attached to chunks. It is immutable; readers
// compare pointers to notice a change.
type Title struct {
	Text string
	URL  string
	At   time.Time
	icy  []byte
}

func NewTitle(text, url string) *Title {
	t := &Title{Text: CleanText(text, maxTitleBytes), URL: CleanText(url, 512), At: time.Now()}
	t.icy = icyBlock(t.Text, t.URL)
	return t
}

// ICY is the ready-to-send metadata block including its length byte.
func (t *Title) ICY() []byte { return t.icy }

func icyBlock(text, url string) []byte {
	// Players look for "';" to find the end of a value.
	esc := func(s string) string { return strings.ReplaceAll(s, "';", "' ;") }
	s := "StreamTitle='" + esc(text) + "';"
	if url != "" {
		s += "StreamUrl='" + esc(url) + "';"
	}
	blocks := (len(s) + 15) / 16
	if blocks > icyMaxBlocks { // unreachable with the limits above
		blocks, s = icyMaxBlocks, s[:icyMaxBlocks*16]
	}
	b := make([]byte, 1+blocks*16)
	b[0] = byte(blocks)
	copy(b[1:], s)
	return b
}

// CleanText drops control characters and cuts s to at most n bytes without splitting a rune.
func CleanText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > n {
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		s = s[:n]
	}
	return s
}

var charsets = map[string]*charmap.Charmap{
	"windows-1254": charmap.Windows1254, "cp1254": charmap.Windows1254,
	"iso-8859-9": charmap.Windows1254, "latin5": charmap.Windows1254,
	"windows-1252": charmap.Windows1252, "cp1252": charmap.Windows1252,
	"iso-8859-1": charmap.Windows1252, "latin1": charmap.Windows1252,
}

// KnownCharset reports whether DecodeText understands name.
func KnownCharset(name string) bool {
	name = strings.ToLower(name)
	return name == "utf-8" || charsets[name] != nil
}

// DecodeText returns raw as UTF-8. Valid UTF-8 is kept as is, because many
// encoders announce a wrong charset; anything else is decoded with the named one.
func DecodeText(raw, charset string) string {
	if utf8.ValidString(raw) {
		return raw
	}
	cm := charsets[strings.ToLower(charset)]
	if cm == nil {
		cm = charmap.Windows1254
	}
	s, err := cm.NewDecoder().String(raw)
	if err != nil {
		return strings.ToValidUTF8(raw, "")
	}
	return s
}
