// Command backup saves the whole installation by the schedule in the panel.
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"
	_ "time/tzdata"

	"rootstation.com/broadcast-server/internal/backup"
)

var version = "dev"

func main() {
	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	arg := ""
	if len(os.Args) > 1 {
		arg = os.Args[1]
	}
	switch arg {
	case "":
	case "version":
		fmt.Println(version)
		return
	case "decrypt": // see restore.sh
		if err := backup.Decrypt(os.Stdout, os.Stdin, os.Getenv("BACKUP_PASSPHRASE")); err != nil {
			fmt.Fprintln(os.Stderr, "ERROR:", err)
			os.Exit(1)
		}
		return
	default:
		fmt.Fprintln(os.Stderr, "usage: backup [version | decrypt]")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	env := map[string]string{}
	for _, k := range backup.EnvNames {
		env[k] = os.Getenv(k)
	}
	c := backup.Config{Dir: "/backups", Sources: backup.Sources{
		DatabaseURL: os.Getenv("DATABASE_URL"), ClickHouseURL: os.Getenv("CLICKHOUSE_URL"), Root: "/",
		Engine: "var/lib/rootstation", Files: []string{"var/lib/rootstation-panel", "var/lib/rootstation-media"}, Archive: "var/lib/rootstation-archive", Own: "var/lib/rootstation-backup",
		Configs: []string{"/etc/rootstation/engine.json", "/etc/rootstation/tsa-ca.pem"}, Env: env,
	}, KeyFile: "/var/lib/rootstation-backup/key"}
	slog.Info("backup service started", "version", version)
	if err := backup.Run(ctx, c); err != nil {
		slog.Error("backup service stopped", "err", err)
		time.Sleep(time.Second)
		os.Exit(1)
	}
}
