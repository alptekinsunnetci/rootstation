package video

import (
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/transcode"
)

// Posters are still pictures of the stream and of recordings.

const (
	posterWidth = 640
	posterEvery = 30 * time.Second
)

// draw lets the transcoder make a JPEG of the beginning of a fragmented MP4.
func (s *Service) draw(name string, parts ...[]byte) ([]byte, error) {
	c, err := transcode.Dial(filepath.Join(s.cfg.TranscodeDir, transcode.Socket), transcode.Request{Name: name, Picture: posterWidth})
	if err != nil {
		return nil, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(20 * time.Second))
	go func() {
		for _, b := range parts {
			if _, err := c.Write(b); err != nil {
				return // it has seen enough
			}
		}
		c.CloseWrite()
	}()
	b, err := c.Picture()
	if err == nil && http.DetectContentType(b) != "image/jpeg" {
		err = av.ErrFormat
	}
	return b, err
}

// poster renews the picture of a running stream.
func (st *station) poster(now time.Time) {
	seg := st.live.Last()
	if st.s.cfg.TranscodeDir == "" || seg == nil || seg.Filler || now.Before(st.posterAt) || !st.drawing.CompareAndSwap(false, true) {
		return
	}
	st.posterAt = now.Add(posterEvery)
	st.s.work.Go(func() {
		defer st.drawing.Store(false)
		b, err := st.s.draw(st.id, seg.Head.Data, seg.Parts[0].Data)
		if err != nil {
			slog.Debug("no picture of the stream", "station", st.id, "err", err)
			return
		}
		st.picture.Store(&b)
	})
}

// recordingPoster makes the picture of a recording, from its second half
// minute if it is long enough.
func (s *Service) recordingPoster(r recording) {
	if s.cfg.TranscodeDir == "" || r.Count == 0 {
		return
	}
	n := min(int(30*float64(r.Count)/max(r.Seconds, 1)), r.Count/2)
	f, offset, size, err := s.library.open(&r, n, 1)
	if err != nil {
		return
	}
	defer f.Close()
	head, seg := make([]byte, r.Head), make([]byte, size)
	if _, err = f.ReadAt(head, 0); err == nil {
		_, err = f.ReadAt(seg, offset)
	}
	var b []byte
	if err == nil {
		b, err = s.draw(r.Station, head, seg)
	}
	if err == nil {
		err = os.WriteFile(s.library.file(&r, ".jpg"), b, 0o600)
	}
	if err != nil {
		slog.Warn("no picture of the recording", "station", r.Station, "recording", r.ID, "err", err)
	}
}

func sendPoster(w http.ResponseWriter, b []byte, seconds int) {
	w.Header().Set("Content-Type", "image/jpeg")
	w.Header().Set("Cache-Control", "public, max-age="+strconv.Itoa(seconds))
	w.Header().Set("Content-Length", strconv.Itoa(len(b)))
	w.Write(b)
}
