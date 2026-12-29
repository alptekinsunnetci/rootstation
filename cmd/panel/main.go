// Command panel serves the management API and web interface.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata" // the image has no time zone files

	"rootstation.com/broadcast-server/internal/panel"
	"rootstation.com/broadcast-server/web"
)

var version = "dev"

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "health" {
		r, err := (&http.Client{Timeout: 3 * time.Second}).Get("http://127.0.0.1:8080/healthz")
		if err != nil || r.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "engine-update" { // see update.sh
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		answer, err := panel.EngineUpdate(ctx, panel.FromEnv().DatabaseURL, os.Args[2:])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
		if answer != "" {
			fmt.Println(answer)
		}
		return
	}
	if len(os.Args) == 3 && os.Args[1] == "reset-password" {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		pw, err := panel.ResetPassword(ctx, panel.FromEnv().DatabaseURL, os.Args[2])
		if err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
		fmt.Println("New password:", pw)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	cfg := panel.FromEnv()
	cfg.Version = version
	s, err := panel.New(ctx, cfg, web.Files())
	if err == nil {
		slog.Info("panel started", "version", version, "listen", cfg.Listen)
		err = s.Run(ctx)
	}
	if err != nil && ctx.Err() == nil {
		slog.Error("panel stopped", "err", err)
		os.Exit(1)
	}
}
