package engine

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/stream"
)

func readStats(t *testing.T, e *Engine) (out []events.Stat, raw string) {
	t.Helper()
	b, _, err := e.stats.Read(events.Cursor{}, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	for line := range bytes.Lines(b) {
		var s events.Stat
		if err := json.Unmarshal(line, &s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	return out, string(b)
}

func TestStatisticsWithoutPersonalData(t *testing.T) {
	t.Parallel()
	e := startEngine(t, baseSnapshot(), nil)
	broadcast(t, e, "/radyo1/canli", audio.MP3, 1)
	m := e.lookup("/radyo1/canli")
	m.SetTitle(stream.NewTitle("Birinci", ""))
	waitFor(t, "first title", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.song.title != nil && m.song.title.Text == "Birinci"
	})
	p := listen(t, e, "/radyo1/canli", audio.MP3, false)
	q := listen(t, e, "/radyo1/canli", audio.MP3, false)
	waitFor(t, "audio", func() bool { return p.heard(1) && q.heard(1) })
	p.resp.Body.Close()
	waitFor(t, "one left", func() bool { return m.listenerCount() == 1 })
	m.SetTitle(stream.NewTitle("İkinci", ""))
	waitFor(t, "second title", func() bool { m.mu.Lock(); defer m.mu.Unlock(); return m.song.title.Text == "İkinci" })
	e.recordMinute(time.Now())
	e.Close()

	stats, raw := readStats(t, e)
	if strings.Contains(raw, "127.0.0.1") || strings.Contains(raw, "Go-http-client") {
		t.Fatal("personal data in statistics:", raw)
	}
	var sent int64
	var sessions, minutes int
	songs := map[string]*events.Song{}
	for _, s := range stats {
		switch {
		case s.Session != nil:
			sessions++
			sent += s.Session.Bytes
			if s.Session.ServerID != "srv1" || s.Session.Player == "" {
				t.Errorf("%+v", s.Session)
			}
		case s.Minute != nil && s.Minute.Station == "radyo1" && s.Minute.Listeners == 1 && s.Minute.Peak == 2:
			minutes++
		case s.Song != nil:
			songs[s.Song.Title] = s.Song
		}
	}
	if sessions != 2 || sent != m.bytesOut.Load() {
		t.Fatalf("%d sessions, %d bytes, engine counted %d", sessions, sent, m.bytesOut.Load())
	}
	if minutes != 1 {
		t.Fatal("minute record missing", raw)
	}
	if s := songs["Birinci"]; s == nil || s.ListenersStart != 0 || s.ListenersEnd != 1 || s.Joined != 2 || s.Left != 1 {
		t.Fatalf("%+v", s)
	}
	if songs["İkinci"] == nil {
		t.Fatal("last song not closed at shutdown")
	}
}
