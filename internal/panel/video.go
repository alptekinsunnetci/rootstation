package panel

import (
	"context"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"rootstation.com/broadcast-server/internal/config"
)

// The video service runs in its own container. The panel sends it the video
// stations and reads its state and its records, like those of an engine.

const (
	radioKind = "radio"

	// videoEdge stands for the video service in the tables that count for each
	// server. No server can have this name.
	videoEdge = "+video"

	defaultVideoKbps = 8000
)

// videoLoop is syncLoop for the video service. They are apart, so that one
// that hangs does not delay the other.
func (s *Server) videoLoop(ctx context.Context) {
	t := time.NewTicker(3 * time.Second)
	defer t.Stop()
	var lastTraffic time.Time
	for {
		c, cancel := context.WithTimeout(ctx, 25*time.Second)
		st, err := s.video.status(c)
		if err == nil {
			s.videoLive.Store(st)
			snap, serr := s.buildSnapshot(c, s.db)
			if err = serr; err == nil {
				err = putConfig(c, s.video, videoSnapshot(snap), st.ConfigHash)
			}
			if err == nil && time.Since(lastTraffic) >= 15*time.Second {
				lastTraffic = time.Now()
				err = s.recordLive(c, videoEdge, st)
			}
		}
		if ctx.Err() == nil {
			note("video service", &s.videoErr, err)
		}
		cancel()
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.videoNow:
		}
	}
}

// videoStatus returns nil while the video service does not answer.
func (s *Server) videoStatus() *engineStatus {
	if s.video == nil || s.videoErr.Load() != nil {
		return nil
	}
	return s.videoLive.Load()
}

// engineSnapshot is the part of the configuration that the engine needs. An
// engine that does not know video yet gets nothing it would refuse.
func engineSnapshot(all *config.Snapshot, video bool) *config.Snapshot {
	s := *all
	s.Limits.MaxViewers = 0 // the video service counts them
	s.Stations = slices.Clone(all.Stations)
	if !video {
		s.Limits.VideoMbps = 0
		s.Stations = slices.DeleteFunc(s.Stations, func(st config.Station) bool { return st.IsVideo() })
	}
	for i := range s.Stations {
		if st := &s.Stations[i]; st.IsVideo() {
			st.Video, st.SourcePasswordHash = nil, "" // only the video service checks encoders
		}
	}
	return &s
}

// videoSnapshot is the part for the video service.
func videoSnapshot(all *config.Snapshot) *config.Snapshot {
	s := config.Snapshot{Limits: all.Limits, Blocks: all.Blocks}
	for _, st := range all.Stations {
		if st.IsVideo() {
			s.Stations = append(s.Stations, st)
		}
	}
	return &s
}

// videoReady reports why no video station can be made.
func (s *Server) videoReady() error {
	if s.video == nil {
		return fail(http.StatusConflict, "video_missing", "the video service is not installed")
	}
	if st := s.live.Load(); st == nil || !st.Video {
		return fail(http.StatusConflict, "video_engine", "the streaming engine does not support video yet; it has to be updated first")
	}
	return nil
}

// streamKey is what the encoder of a video station sends as its key.
func streamKey(id, password string) string { return id + "_" + password }

var errVideoStation = fail(http.StatusConflict, "video_station", "a video station does not have this")

// radio refuses changes that a video station has no use for.
func (s *station) radio() error {
	if s.Kind == config.KindVideo {
		return errVideoStation
	}
	return nil
}

func (s *Server) videoListeners(ctx context.Context, station string) []engineListener {
	if s.videoStatus() == nil {
		return nil
	}
	list, err := s.video.listeners(ctx, station)
	if err != nil {
		slog.Warn("viewers of the video service", "err", err)
	}
	for i := range list {
		if list[i].Server == "" {
			list[i].Server = s.cfg.ServerID
		}
	}
	return list
}
