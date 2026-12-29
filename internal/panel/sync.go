package panel

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"

	"rootstation.com/broadcast-server/internal/config"
)

// note keeps the last error in p for the panel and logs changes.
func note(what string, p *atomic.Pointer[string], err error) {
	old := p.Load()
	if err == nil {
		if old != nil {
			slog.Info(what + " works again")
		}
		p.Store(nil)
		return
	}
	msg := err.Error()
	if old == nil || *old != msg {
		slog.Error(what, "err", err)
	}
	p.Store(&msg)
}

// syncLoop keeps the engine's configuration equal to the database and
// collects live state. The engine keeps running if any of this fails.
func (s *Server) syncLoop(ctx context.Context) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	var lastTraffic time.Time
	for {
		c, cancel := context.WithTimeout(ctx, 25*time.Second)
		st, err := s.engine.status(c)
		if ctx.Err() == nil {
			note("engine connection", &s.liveErr, err)
		}
		if err == nil {
			s.live.Store(st)
			err = s.pushConfig(c, st)
			if err == nil && time.Since(lastTraffic) >= 15*time.Second {
				lastTraffic = time.Now()
				err = s.recordLive(c, "", st)
			}
			if ctx.Err() == nil {
				note("configuration sync", &s.syncErr, err)
			}
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.syncNow:
		}
	}
}

func (s *Server) pushConfig(ctx context.Context, st *engineStatus) error {
	snap, err := s.buildSnapshot(ctx, s.db)
	if err != nil {
		return err
	}
	return putConfig(ctx, s.engine, engineSnapshot(snap, st.Video), st.ConfigHash)
}

// putConfig sends snap unless the engine has it already.
func putConfig(ctx context.Context, e *engineClient, snap *config.Snapshot, have string) error {
	b, err := json.Marshal(snap)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	if hex.EncodeToString(sum[:]) == have {
		return nil
	}
	return e.do(ctx, "PUT", "/v1/config", b, nil)
}

var bitrates = []int{32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}

func nearestBitrate(k int) int {
	best := bitrates[0]
	for _, b := range bitrates {
		if abs(b-k) < abs(best-k) {
			best = b
		}
	}
	return best
}

// backupBitrate is what the backup file of a live mount is converted to.
func backupBitrate(m engineMount) int {
	if strings.Contains(m.Codec, "flac") {
		return 0 // has none to choose
	}
	return nearestBitrate(m.Bitrate)
}

func abs(n int) int { return max(n, -n) }

// recordLive adds up traffic and remembers the format of live mounts, which
// decides how the backup file is converted. The main server has the edge id "", the
// video service videoEdge.
func (s *Server) recordLive(ctx context.Context, edge string, st *engineStatus) error {
	changed := false
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		type prev struct {
			started time.Time
			bytes   int64
		}
		old := map[string]prev{}
		rows, err := tx.Query(ctx, `SELECT station_id, mount, engine_started, bytes FROM traffic_counters WHERE edge = $1`, edge)
		if err != nil {
			return err
		}
		var sid, mount string
		var p prev
		if _, err := pgx.ForEachRow(rows, []any{&sid, &mount, &p.started, &p.bytes}, func() error { old[sid+"/"+mount] = p; return nil }); err != nil {
			return err
		}
		b := &pgx.Batch{}
		started := st.Started.Truncate(time.Microsecond) // PostgreSQL precision
		traffic := map[string]int64{}
		for _, m := range st.Mounts {
			p, seen := old[m.Station+"/"+m.Mount]
			delta := m.BytesOut
			if seen && p.started.Equal(started) && m.BytesOut >= p.bytes {
				delta -= p.bytes
			}
			if delta > 0 || !seen {
				traffic[m.Station] += delta
				b.Queue(`INSERT INTO traffic_counters (station_id, mount, engine_started, bytes, edge) VALUES ($1, $2, $3, $4, $5)
					ON CONFLICT (edge, station_id, mount) DO UPDATE SET engine_started = excluded.engine_started, bytes = excluded.bytes`, m.Station, m.Mount, started, m.BytesOut, edge)
			}
			if edge == "" && m.State == "live" && m.Bitrate > 0 {
				b.Queue(`UPDATE mounts SET codec = $3, sample_rate = $4, channels = $5, bitrate_kbps = $6
					WHERE station_id = $1 AND name = $2 AND (codec, sample_rate, channels) IS DISTINCT FROM ($3, $4, $5)`,
					m.Station, m.Mount, m.Codec, m.SampleRate, m.Channels, backupBitrate(m)).Exec(func(t pgconnTag) error {
					changed = changed || t.RowsAffected() > 0
					return nil
				})
			}
		}
		for id, n := range traffic {
			b.Queue(`INSERT INTO traffic_monthly (station_id, month, bytes) VALUES ($1, $2, $3)
				ON CONFLICT (station_id, month) DO UPDATE SET bytes = traffic_monthly.bytes + excluded.bytes`, id, month(time.Now()), n)
		}
		return tx.SendBatch(ctx, b).Close()
	})
	if changed {
		poke(s.filesNow)
	}
	return err
}
