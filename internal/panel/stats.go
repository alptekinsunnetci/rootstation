package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"net/url"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"rootstation.com/broadcast-server/internal/backup"
	"rootstation.com/broadcast-server/internal/events"
)

func setErr(p interface{ Store(*string) }, err error) {
	if err == nil {
		p.Store(nil)
		return
	}
	s := err.Error()
	p.Store(&s)
}

// statsLoop moves event records from the engine's disk to ClickHouse and
// enforces the retention times. While it fails, records wait on the engine.
func (s *Server) statsLoop(ctx context.Context) {
	t := time.NewTicker(10 * time.Second)
	defer t.Stop()
	ready := false
	nextPrune := time.Now()
	round := func() error {
		err := error(nil)
		if !ready {
			err = s.stats.migrate(ctx)
			ready = err == nil
		}
		if ready {
			// Nothing may be added to a day while its totals are half done.
			err = s.finishRollups(ctx)
		}
		if ready && err == nil {
			err = errors.Join(s.drain(ctx, s.engine, "", "stats"), s.drain(ctx, s.engine, "", "access"))
			if s.videoStatus() != nil {
				err = errors.Join(err, s.drain(ctx, s.video, videoEdge, "stats"), s.drain(ctx, s.video, videoEdge, "access"))
			}
			for _, x := range s.edgeList() {
				if x.status() != nil { // the page of the servers shows the others
					err = errors.Join(err, s.drain(ctx, x.client, x.ID, "stats"), s.drain(ctx, x.client, x.ID, "access"))
				}
			}
			if time.Now().After(nextPrune) {
				nextPrune = time.Now().Add(time.Hour)
				detail, perr := s.enforceRetention(ctx, time.Now())
				if perr != nil {
					nextPrune = time.Now().Add(time.Minute)
					detail = perr.Error()
					slog.Error("retention", "err", perr)
				}
				if _, derr := s.db.Exec(ctx, `INSERT INTO job_results (job, ok, detail) VALUES ('retention', $1, $2)
					ON CONFLICT (job) DO UPDATE SET at = now(), ok = excluded.ok, detail = excluded.detail`, perr == nil, detail); derr != nil {
					err = errors.Join(err, derr)
				}
			}
		}
		return err
	}
	for {
		err := s.unlessBackup(ctx, round)
		if ctx.Err() != nil {
			return
		}
		if err != nil && s.statsErr.Load() == nil {
			slog.Error("statistics", "err", err)
		}
		setErr(&s.statsErr, err)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// unlessBackup runs f, but not while a backup copies the two databases, which
// have to fit together. The records wait on the engine meanwhile.
func (s *Server) unlessBackup(ctx context.Context, f func() error) error {
	conn, err := s.db.Acquire(ctx)
	if err != nil {
		return err
	}
	defer conn.Release()
	free := false
	if err := conn.QueryRow(ctx, `SELECT pg_try_advisory_lock_shared($1)`, backup.StatsLock).Scan(&free); err != nil || !free {
		return err
	}
	defer func() {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(c, `SELECT pg_advisory_unlock_shared($1)`, backup.StatsLock); err != nil {
			conn.Conn().Close(c) // this releases it, too
		}
	}()
	return f()
}

// fetchSpool reads the next batch after c. When limit is set, the batch ends
// exactly there.
func (c *engineClient) fetchSpool(ctx context.Context, name string, after, limit events.Cursor) ([]byte, events.Cursor, error) {
	req, err := http.NewRequestWithContext(ctx, "GET", "http://engine/v1/spool/"+name+"?after="+after.String(), nil)
	if err != nil {
		return nil, after, err
	}
	r, err := c.http.Do(req)
	if err != nil {
		return nil, after, err
	}
	defer r.Body.Close()
	b, err := io.ReadAll(r.Body)
	if err == nil && r.StatusCode != http.StatusOK {
		err = fmt.Errorf("engine: %s", r.Status)
	}
	if err != nil {
		return nil, after, err
	}
	next, err := events.ParseCursor(r.Header.Get("X-Cursor"))
	if err != nil {
		return nil, after, err
	}
	if limit != (events.Cursor{}) {
		start := int64(0)
		if limit.Seg == after.Seg {
			start = after.Off
		}
		n := limit.Off - start
		if next.Seg != limit.Seg || n < 0 || n > int64(len(b)) {
			return nil, limit, nil // the engine no longer has it; skip rather than stop for ever
		}
		return b[:n], limit, nil
	}
	return b, next, nil
}

func (s *Server) drain(ctx context.Context, e *engineClient, edge, name string) error {
	key := name
	if edge != "" {
		key = edge + "/" + name
	}
	m, _ := s.drainMu.LoadOrStore(key, &sync.Mutex{}) // two readers would store records twice
	m.(*sync.Mutex).Lock()
	defer m.(*sync.Mutex).Unlock()
	s.rollMu.RLock()
	defer s.rollMu.RUnlock()
	for {
		var cur, pend string
		err := s.db.QueryRow(ctx, `SELECT cursor, pending FROM spool_cursors WHERE name = $1`, key).Scan(&cur, &pend)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		after, err1 := events.ParseCursor(cur)
		limit, err2 := events.ParseCursor(pend)
		if err := errors.Join(err1, err2); err != nil {
			return err
		}
		b, next, err := e.fetchSpool(ctx, name, after, limit)
		if err != nil {
			return err
		}
		if len(b) == 0 && next == after {
			return nil
		}
		save := func(cursor, pending events.Cursor) error {
			p := ""
			if pending != (events.Cursor{}) {
				p = pending.String()
			}
			_, err := s.db.Exec(ctx, `INSERT INTO spool_cursors (name, cursor, pending) VALUES ($1, $2, $3)
				ON CONFLICT (name) DO UPDATE SET cursor = excluded.cursor, pending = excluded.pending`, key, cursor.String(), p)
			return err
		}
		if len(b) > 0 {
			if err := save(after, next); err != nil {
				return err
			}
			if err := s.store(ctx, name, key+"@"+next.String(), b); err != nil {
				return err
			}
		}
		if err := save(next, events.Cursor{}); err != nil {
			return err
		}
		if err := e.do(ctx, "POST", "/v1/spool/"+name+"/ack?consumer=panel&cursor="+url.QueryEscape(next.String()), nil, nil); err != nil {
			return err
		}
		if len(b) == 0 {
			return nil
		}
	}
}

func (s *Server) store(ctx context.Context, name, token string, b []byte) error {
	parts := map[string]*bytes.Buffer{}
	add := func(table string, v any) {
		if parts[table] == nil {
			parts[table] = &bytes.Buffer{}
		}
		json.NewEncoder(parts[table]).Encode(v)
	}
	for line := range bytes.Lines(b) {
		if name == "access" {
			var a events.Access
			if err := json.Unmarshal(line, &a); err != nil {
				slog.Warn("unreadable access record skipped", "err", err)
				continue
			}
			if a.Phase != "close" {
				continue
			}
			add("access_log", map[string]any{"server_id": a.ServerID, "id": a.ID, "service": a.Service, "src_ip": orAny(a.SrcIP), "src_port": a.SrcPort,
				"dst_ip": orAny(a.DstIP), "dst_port": a.DstPort, "start": a.Start, "end": a.End, "bytes_sent": a.BytesSent, "bytes_received": a.BytesReceived,
				"account": a.Account, "method": a.Method, "url": a.URL, "status": a.Status, "station": a.Station, "mount": a.Mount, "reason": a.Reason})
			continue
		}
		var st events.Stat
		if err := json.Unmarshal(line, &st); err != nil {
			slog.Warn("unreadable statistics record skipped", "err", err)
			continue
		}
		switch {
		case st.Session != nil:
			st.Session.Seconds = max(st.Session.Seconds, 0) // the clock may have been set back
			add("sessions", st.Session)
		case st.Minute != nil:
			add("minutes", st.Minute)
		case st.Song != nil:
			add("songs", st.Song)
		}
	}
	for table, buf := range parts {
		lost, err := s.stats.insertLenient(ctx, table, token, bytes.SplitAfter(bytes.TrimSuffix(buf.Bytes(), []byte("\n")), []byte("\n")))
		if err != nil {
			return err
		}
		if lost > 0 {
			slog.Error("records refused by the statistics database were skipped", "table", table, "records", lost)
		}
	}
	return nil
}

func orAny(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return "::"
	}
	return a.WithZone("").String()
}

// Report dimensions and the column each one groups by.
var dimensions = []struct{ name, expr string }{
	{"total", "''"}, {"country", "country"}, {"city", "if(city = '', '', concat(city, ', ', country))"},
	{"asn", "if(asn = 0, '', concat('AS', toString(asn), ' ', as_org))"}, {"player", "player"}, {"device", "device"}, {"kind", "kind"}, {"mount", "mount"},
}

const otherGroup = "Diğer"

type partition struct {
	Partition string `json:"partition"`
}

// enforceRetention deletes expired addresses and turns expired sessions into
// daily totals. It returns three numbers for the panel: deleted days and rows
// of addresses, and days of sessions turned into totals.
func (s *Server) enforceRetention(ctx context.Context, now time.Time) (string, error) {
	set, err := s.settings(ctx)
	if err != nil {
		return "", err
	}
	parts := func(table string, before time.Time) ([]partition, error) {
		return query[partition](ctx, s.stats, `SELECT DISTINCT partition FROM system.parts WHERE active AND database = currentDatabase() AND table = {t:String}
			AND toDate(partition) < toDate({d:String}) ORDER BY partition`, params{"t": table, "d": before.UTC().Format(time.DateOnly)})
	}
	ipLimit := now.AddDate(0, 0, -set.Retention.IPDays)
	old, err := parts("access_log", ipLimit)
	if err != nil {
		return "", err
	}
	for _, p := range old {
		if err := s.stats.exec(ctx, "ALTER TABLE access_log DROP PARTITION '"+p.Partition+"'", nil); err != nil {
			return "", err
		}
	}
	// The day on the limit is only partly expired.
	type count struct {
		N uint64 `json:"n"`
	}
	rest, err := query[count](ctx, s.stats, `SELECT count() AS n FROM access_log WHERE end < {t:DateTime('UTC')}`, params{"t": ipLimit})
	if err != nil {
		return "", err
	}
	if rest[0].N > 0 {
		if err := s.stats.exec(ctx, `ALTER TABLE access_log DELETE WHERE end < {t:DateTime('UTC')}`, params{"t": ipLimit, "set:mutations_sync": 1}); err != nil {
			return "", err
		}
	}
	expired, err := parts("sessions", now.AddDate(0, 0, -set.Retention.SessionDays))
	if err != nil {
		return "", err
	}
	for _, p := range expired {
		if _, err := s.db.Exec(ctx, `INSERT INTO rollups (day, run) VALUES ($1, $2) ON CONFLICT DO NOTHING`, p.Partition, randomToken(16)); err != nil {
			return "", err
		}
		if err := s.finishRollups(ctx); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("%d %d %d", len(old), rest[0].N, len(expired)), nil
}

// finishRollups turns the sessions of the noted days into totals. It can be
// repeated after a failure at any point.
func (s *Server) finishRollups(ctx context.Context) error {
	type rollup struct{ Day, Run string }
	rows, err := s.db.Query(ctx, `SELECT day::text, run FROM rollups ORDER BY day`)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[rollup])
	if err != nil || len(list) == 0 {
		return err
	}
	set, err := s.settings(ctx)
	if err != nil {
		return err
	}
	s.rollMu.Lock() // no reports and no new sessions meanwhile
	defer s.rollMu.Unlock()
	for _, r := range list {
		for _, d := range dimensions {
			// Small groups lose their name before the detailed records go. A
			// partition is a day in UTC and holds parts of two local days, so
			// the size of a group is what the partition holds, what its
			// neighbours still hold and what is already in the totals.
			value := "if(sessions_ + others_ + before_ < {min:UInt32} AND v != '' AND {dim:String} NOT IN ('mount', 'kind'), {other:String}, v)"
			if err := s.stats.exec(ctx, `INSERT INTO daily SELECT date, station, {dim:String}, `+value+` AS value, sum(sessions_), sum(seconds_), sum(bytes_) FROM (
				SELECT date, station, v, countIf(here) AS sessions_, countIf(NOT here) AS others_, sumIf(seconds, here) AS seconds_, sumIf(bytes, here) AS bytes_ FROM (
					SELECT toDate(end) = toDate({p:String}) AS here, toDate(end, {tz:String}) AS date, toString(station) AS station, toString(`+d.expr+`) AS v, seconds, bytes
					FROM sessions WHERE toDate(end) BETWEEN toDate({p:String}) - 1 AND toDate({p:String}) + 1)
				GROUP BY date, station, v HAVING sessions_ > 0) AS s
				LEFT JOIN (SELECT date, toString(station) AS station, value AS v, sum(sessions) AS before_ FROM daily
					WHERE dim = {dim:String} AND date BETWEEN toDate({p:String}) - 1 AND toDate({p:String}) + 1 GROUP BY date, station, v) AS t USING (date, station, v)
				GROUP BY date, station, value`,
				params{"dim": d.name, "tz": set.General.Timezone, "p": r.Day, "min": set.Retention.MinGroup, "other": otherGroup,
					"set:insert_deduplication_token": "daily-" + r.Run + "-" + d.name, "set:insert_deduplicate": 1}); err != nil {
				return err
			}
		}
		if err := s.stats.exec(ctx, "ALTER TABLE sessions DROP PARTITION '"+r.Day+"'", nil); err != nil {
			return err
		}
		if _, err := s.db.Exec(ctx, `DELETE FROM rollups WHERE day = $1`, r.Day); err != nil {
			return err
		}
	}
	return nil
}
