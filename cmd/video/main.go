// Command video is the video service of the rootStation Broadcast Server.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"rootstation.com/broadcast-server/internal/restream"
	"rootstation.com/broadcast-server/internal/video"
	"rootstation.com/broadcast-server/internal/videolink"
)

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "video:", err)
		os.Exit(1)
	}
}

func run() error {
	cfg := video.Config{
		ServerID: env("SERVER_ID", "srv1"), DataDir: env("DATA_DIR", "/var/lib/rootstation-video"), RecordDir: env("RECORD_DIR", "/var/lib/rootstation-recordings"), TranscodeDir: env("TRANSCODE_DIR", "/run/rootstation-transcode"),
		ForwardDir: env("FORWARD_DIR", "/run/rootstation-forward"), RunDir: env("RUN_DIR", "/run/rootstation-video"),
		FilesDir: env("FILES_DIR", "/var/lib/rootstation-media/fallback"), GeoDir: env("GEO_DIR", "/var/lib/rootstation-media/geo"), SourceURL: os.Getenv("SOURCE_CODE_URL"),
	}
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "version":
			fmt.Println(video.Version)
			return nil
		case "health":
			return health(filepath.Join(cfg.RunDir, videolink.ControlSocket))
		case "forward": // sends streams on to other platforms, in a container of its own
			slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
			slog.Info("forwarder started", "version", video.Version)
			f := restream.Server{Private: os.Getenv("FORWARD_PRIVATE") == "1", Max: 500}
			return f.ListenAndServe(filepath.Join(cfg.ForwardDir, restream.Socket))
		}
		return errors.New("usage: video [forward | health | version]")
	}
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	s, err := video.New(cfg)
	if err != nil {
		return err
	}
	defer s.Close()
	if err := s.Start(); err != nil {
		return err
	}
	slog.Info("video service started", "version", video.Version)
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)
	slog.Info("stopping", "signal", (<-sig).String())
	return nil
}

func health(socket string) error {
	c := http.Client{Timeout: 3 * time.Second, Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}}
	r, err := c.Get("http://video/healthz")
	if err != nil {
		return err
	}
	r.Body.Close()
	if r.StatusCode != http.StatusOK {
		return errors.New(r.Status)
	}
	return nil
}
