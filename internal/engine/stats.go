package engine

import (
	"time"

	"rootstation.com/broadcast-server/internal/agent"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/geo"
	"rootstation.com/broadcast-server/internal/stream"
)

// recordSession writes the statistics record of a finished listener. The
// times are cut to seconds, so the record cannot be matched with the access
// record by its timestamps alone.
func (e *Engine) recordSession(m *mount, kind, ua string, where geo.Place, start, end time.Time, bytes int64, reason string) {
	c := agent.Classify(ua)
	e.stats.Append(events.Stat{Session: &events.Session{
		ServerID: e.cfg.ServerID, Station: m.station.id, Mount: m.name, Kind: kind,
		Start: start.UTC().Truncate(time.Second), End: end.UTC().Truncate(time.Second),
		Seconds: int64(end.Sub(start).Round(time.Second) / time.Second), Bytes: bytes,
		Country: where.Country, City: where.City, ASN: where.ASN, ASOrg: where.ASOrg,
		Player: c.Player, Device: c.Device, Reason: reason,
	}})
}

// playedSong is an entry of the list on the station's page.
type playedSong struct {
	Title string    `json:"title"`
	At    time.Time `json:"at"`
}

const recentSongs = 12

type songState struct {
	title        *stream.Title
	start        time.Time
	listeners    int
	joined, left int64
}

// recordStats watches titles every second and counts listeners every minute.
func (e *Engine) recordStats() {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	minute := time.Now().Truncate(time.Minute)
	for {
		select {
		case <-e.stop:
			for _, m := range *e.order.Load() {
				e.finishSong(m, nil, time.Now())
			}
			return
		case now := <-t.C:
			for _, m := range *e.order.Load() {
				var title *stream.Title
				if m.State() == stream.Live {
					title = m.Title()
				}
				e.finishSong(m, title, now)
				e.watchCopy(m)
			}
			e.watchEdges()
			if at := now.Truncate(time.Minute); at.After(minute) || at.Before(minute.Add(-time.Minute)) { // the clock may be set back
				minute = at
				e.recordMinute(at)
			}
		}
	}
}

// finishSong writes a song record when the title of m changed to next.
func (e *Engine) finishSong(m *mount, next *stream.Title, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := &m.song
	if s.title == next || s.title != nil && next != nil && s.title.Text == next.Text {
		return // some encoders repeat the same title
	}
	n := len(m.listeners) + m.hlsListeners + m.remote
	if s.title != nil && s.title.Text != "" && !e.cfg.Edge { // the main server counts for all
		e.stats.Append(events.Stat{Song: &events.Song{
			ServerID: e.cfg.ServerID, Station: m.station.id, Mount: m.name, Title: s.title.Text,
			Start: s.start.UTC().Truncate(time.Second), End: now.UTC().Truncate(time.Second),
			ListenersStart: s.listeners, ListenersEnd: n, Joined: m.joined - s.joined, Left: m.left - s.left,
		}})
	}
	if s.title != nil && s.title.Text != "" {
		old := m.recent[:min(len(m.recent), recentSongs-1)]
		m.recent = append([]playedSong{{s.title.Text, s.start.UTC().Truncate(time.Second)}}, old...) // a new list, others may read the old one
	}
	*s = songState{title: next, start: now, listeners: n, joined: m.joined, left: m.left}
}

func (e *Engine) recordMinute(at time.Time) {
	for _, m := range *e.order.Load() {
		m.mu.Lock()
		n, hls, peak := len(m.listeners)+m.hlsListeners, m.hlsListeners, m.minPeak
		m.minPeak = n
		m.mu.Unlock()
		state := m.State()
		if peak == 0 && state == stream.Idle {
			continue
		}
		e.stats.Append(events.Stat{Minute: &events.Minute{ServerID: e.cfg.ServerID, At: at.UTC(), Station: m.station.id, Mount: m.name,
			Listeners: n, Peak: peak, HLS: hls, State: state.String()}})
	}
}
