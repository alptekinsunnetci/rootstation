package video

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"rootstation.com/broadcast-server/internal/av"
)

// While the encoder is gone, viewers see a video that the station has prepared.
// The media service has converted it, so it only has to be sent at the right time.

const (
	fillAfter      = 3 * time.Second // a short interruption is just waited for
	defaultFill    = 10              // minutes
	maxFillerFrame = 8 << 20
)

type closer func()

func (f closer) Close() error { f(); return nil }

// fill plays the prepared video as the source of the station until the
// encoder is back or the time is up.
func (st *station) fill() {
	c := st.cfg.Load().Video
	if c.Backup == "" || !filepath.IsLocal(c.Backup) {
		return
	}
	ctx, cancel := context.WithCancel(st.s.ctx)
	defer cancel()
	src := &source{id: newID(), conn: closer(cancel), started: time.Now(), filler: true, done: make(chan struct{})}
	st.mu.Lock()
	if st.src != nil || st.removed || st.s.closing.Load() {
		st.mu.Unlock()
		return
	}
	st.src, st.idle = src, time.Time{}
	st.mu.Unlock()
	minutes := c.BackupMinutes
	if minutes <= 0 {
		minutes = defaultFill
	}
	slog.Info("backup video begins", "station", st.id)
	err := st.play(ctx, src, filepath.Join(st.s.cfg.FilesDir, c.Backup), time.Now().Add(time.Duration(minutes)*time.Minute))
	if err != nil && ctx.Err() == nil {
		slog.Error("backup video not usable", "station", st.id, "err", err)
		st.note("backup")
	}
	st.detach(src, quietEnd)
	slog.Info("backup video ends", "station", st.id)
}

// play repeats the file until the given time.
func (st *station) play(ctx context.Context, src *source, name string, until time.Time) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	defer f.Close()
	in := input{st: st, src: src, breaks: st.live.Breaks()}
	begin, end := time.Now(), int64(0)
	wait := time.NewTimer(0)
	defer wait.Stop()
	for {
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return err
		}
		if err := av.ReadFLVHead(f); err != nil {
			return err
		}
		var tags av.Tags
		first, last, step, pictures := int64(-1), int64(0), int64(0), 0
		for {
			kind, ms, body, err := av.ReadTag(f, maxFillerFrame)
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				break
			}
			if err != nil {
				return err
			}
			if kind != 8 && kind != 9 {
				continue
			}
			p, err := tags.Tag(kind == 9, ms, body)
			if err != nil {
				return err
			}
			if p == nil {
				continue
			}
			if first < 0 {
				first = p.DTS
			}
			if p.Video {
				step, last = p.DTS-last, p.DTS
				pictures++
			}
			p.DTS, p.PTS = p.DTS-first+end, p.PTS-first+end
			if d := time.Until(begin.Add(time.Duration(p.DTS) * time.Second / av.Clock)); d > 0 {
				wait.Reset(d)
				select {
				case <-wait.C:
				case <-ctx.Done():
					return nil
				}
			}
			now := time.Now()
			if now.After(until) || ctx.Err() != nil {
				return nil
			}
			if err := in.write(p, tags.Video, tags.Audio, now); err != nil {
				return err
			}
		}
		if pictures < 2 {
			return av.ErrFormat
		}
		end += last - first + step
	}
}
