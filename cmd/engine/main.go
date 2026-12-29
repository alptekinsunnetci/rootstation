// Command engine is the rootStation Broadcast Server streaming engine.
package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/engine"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "engine:", err)
		os.Exit(1)
	}
}

func run() error {
	path := flag.String("config", "/etc/rootstation/engine.json", "configuration file")
	check := flag.Bool("check", false, "check the configuration and exit")
	health := flag.String("health", "", "query this /healthz URL and exit")
	flag.Usage = func() {
		fmt.Fprint(flag.CommandLine.Output(), "usage: engine [flags]\n       engine hash-password   reads a password from stdin and prints its hash\n       engine join-code       prints the code that adds this edge server in the panel\n       engine version\n")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.Arg(0) == "version" {
		fmt.Println(engine.Version)
		return nil
	}
	if flag.Arg(0) == "hash-password" {
		return hashPassword()
	}
	if flag.Arg(0) == "join-code" {
		cfg, err := config.LoadEngine(*path)
		if err != nil {
			return err
		}
		code, err := engine.JoinCode(cfg)
		if err == nil {
			fmt.Println(code)
		}
		return err
	}
	if *health != "" {
		c := http.Client{Timeout: 3 * time.Second}
		r, err := c.Get(*health)
		if err != nil {
			return err
		}
		r.Body.Close()
		if r.StatusCode != http.StatusOK {
			return errors.New(r.Status)
		}
		return nil
	}

	slog.SetDefault(slog.New(slog.NewJSONHandler(os.Stderr, nil)))
	cfg, err := config.LoadEngine(*path)
	if err != nil {
		return err
	}
	snap, err := config.LoadSnapshot(cfg.StationsFile)
	if errors.Is(err, fs.ErrNotExist) && !*check {
		slog.Warn("no station file yet, starting empty", "file", cfg.StationsFile)
		snap, err = config.ParseSnapshot([]byte("{}"))
	}
	if err != nil {
		return err
	}
	if *check {
		fmt.Printf("ok: %d stations\n", len(snap.Stations))
		return nil
	}
	e, err := engine.New(cfg)
	if err != nil {
		return err
	}
	defer e.Close()
	if err := e.Apply(snap); err != nil {
		return err
	}
	if err := e.Start(); err != nil {
		return err
	}
	slog.Info("engine started", "version", engine.Version, "listen", cfg.Listen, "server_id", cfg.ServerID)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP)
	for s := range sig {
		if s != syscall.SIGHUP {
			slog.Info("stopping", "signal", s.String())
			return nil
		}
		if err := e.Reload(); err != nil {
			slog.Error("reload failed, keeping the running configuration", "err", err)
		}
	}
	return nil
}

func hashPassword() error {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		return errors.New("no password on stdin")
	}
	h, err := auth.HashPassword(strings.TrimRight(line, "\r\n"))
	if err != nil {
		return err
	}
	fmt.Println(h)
	return nil
}
