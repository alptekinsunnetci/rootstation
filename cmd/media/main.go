// Command media runs the conversion service.
package main

import (
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"time"

	"rootstation.com/broadcast-server/internal/media"
	"rootstation.com/broadcast-server/internal/transcode"
)

var version = "dev"

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "transcode" { // a container of its own, for video stations
		transcoder()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "health" {
		r, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://127.0.0.1:8090/healthz")
		if err != nil || r.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	dir := os.Getenv("MEDIA_DIR")
	if dir == "" {
		dir = "/var/lib/rootstation-media"
	}
	for _, d := range []string{"uploads", "fallback"} {
		if err := os.MkdirAll(filepath.Join(dir, d), 0o750); err != nil {
			slog.Error("media directory", "err", err)
			os.Exit(1)
		}
	}
	socket := os.Getenv("ENCODER_SOCKET")
	if socket == "" {
		socket = "/run/rootstation-media/encoder.sock"
	}
	limit, _ := strconv.Atoi(os.Getenv("MAX_ENCODERS"))
	if limit <= 0 {
		limit = 8 * runtime.NumCPU()
	}
	go func() { // without it only the extra qualities are missing
		slog.Error("live encoding is not available", "err", media.NewEncoders(limit).ListenAndServe(socket))
	}()
	srv := &http.Server{Addr: ":8090", Handler: media.New(dir, 1).Handler(), ReadHeaderTimeout: 10 * time.Second}
	slog.Info("media service started")
	if err := srv.ListenAndServe(); err != nil {
		slog.Error("stopped", "err", err)
		os.Exit(1)
	}
}

// transcoder makes the smaller qualities of video stations.
func transcoder() {
	dir := os.Getenv("TRANSCODE_DIR")
	if dir == "" {
		dir = "/run/rootstation-transcode"
	}
	limit, _ := strconv.Atoi(os.Getenv("MAX_TRANSCODERS"))
	if limit <= 0 {
		limit = max(runtime.NumCPU()/4, 1)
	}
	slog.Info("transcoder started", "streams", limit)
	slog.Error("stopped", "err", transcode.NewServer(limit).ListenAndServe(filepath.Join(dir, transcode.Socket)))
	os.Exit(1)
}
