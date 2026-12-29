// Command archive5651 runs the traffic record archive and checks its files.
package main

import (
	"bytes"
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	_ "time/tzdata"

	"rootstation.com/broadcast-server/internal/archive"
)

func env(k, def string) string {
	if p := os.Getenv(k + "_FILE"); p != "" {
		if b, err := os.ReadFile(p); err == nil {
			return strings.TrimSpace(string(b))
		}
	}
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

var version = "dev"

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "verify" {
		os.Exit(verify(os.Args[2:]))
	}
	health := flag.Bool("health", false, "check the running service and exit")
	flag.Parse()
	addr := env("LISTEN", ":8095")
	if *health {
		r, err := http.Get("http://127.0.0.1" + addr[strings.LastIndex(addr, ":"):] + "/healthz")
		if err != nil || r.StatusCode != http.StatusOK {
			os.Exit(1)
		}
		return
	}
	if err := serve(addr); err != nil {
		slog.Error("archive stopped", "err", err)
		os.Exit(1)
	}
}

func serve(addr string) error {
	key, err := archive.LoadKey(keyPath())
	if err != nil {
		return err
	}
	loc, err := time.LoadLocation(env("ARCHIVE_TIMEZONE", "Europe/Istanbul"))
	if err != nil {
		return err
	}
	roots, err := loadRoots(os.Getenv("TSA_CA_FILE"))
	if err != nil {
		return err
	}
	token := env("ARCHIVE_TOKEN", "")
	if token == "" {
		return errors.New("ARCHIVE_TOKEN is not set")
	}
	s, err := archive.NewService(archive.Config{
		Dir: env("ARCHIVE_DIR", "/data"), Key: key, Location: loc, Socket: env("ENGINE_SOCKET", "/run/rootstation/engine.sock"), Video: env("VIDEO_SOCKET", ""),
		NTPServer: env("NTP_SERVER", "pool.ntp.org"), Token: token, Roots: roots,
	})
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	srv := &http.Server{Addr: addr, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	fail := make(chan error, 1)
	go func() { fail <- srv.ListenAndServe() }()
	done := make(chan struct{})
	go func() { s.Run(ctx); close(done) }()
	select {
	case err = <-fail:
		stop()
	case <-ctx.Done():
		c, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		srv.Shutdown(c)
	}
	<-done
	return err
}

// loadRoots returns the roots that timestamps must lead to: the well-known
// ones and those in file, which may be empty.
func loadRoots(file string) (*x509.CertPool, error) {
	p, err := x509.SystemCertPool()
	if err != nil {
		p = x509.NewCertPool()
	}
	if file == "" {
		return p, nil
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	if bytes.Contains(b, []byte("-----BEGIN")) && !p.AppendCertsFromPEM(b) {
		return nil, fmt.Errorf("%s has no readable certificate", file)
	}
	return p, nil
}

// verify checks the whole archive or one exported package. It returns 1 when
// something was changed and 2 when nothing was changed as far as can be seen,
// but a trusted timestamp that proves it is missing.
func verify(args []string) int {
	fs := flag.NewFlagSet("verify", flag.ExitOnError)
	dir := fs.String("dir", env("ARCHIVE_DIR", "/data"), "archive directory")
	keyFile := fs.String("key", keyPath(), "key of the archive")
	ca := fs.String("tsa-ca", os.Getenv("TSA_CA_FILE"), "PEM file with the root of the timestamp service")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "archive5651 verify [flags]              check all files of the archive\narchive5651 verify [flags] PACKAGE.zip  check an exported package; no key needed")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	roots, err := loadRoots(*ca)
	var res []archive.Result
	if err == nil && fs.NArg() > 0 {
		var f *os.File
		if f, err = os.Open(fs.Arg(0)); err == nil {
			defer f.Close()
			var st os.FileInfo
			if st, err = f.Stat(); err == nil {
				res, err = archive.VerifyExport(f, st.Size(), roots)
			}
		}
	} else if err == nil {
		var key []byte
		if key, err = archive.LoadKey(*keyFile); err == nil {
			res, err = archive.VerifyDir(*dir, key, roots)
		}
	}
	if err != nil {
		fmt.Println("FAILED:", err)
		return 1
	}
	code := 0
	for _, r := range res {
		state := "OK"
		if r.Open {
			state = "OPEN (not closed yet)"
		}
		if !r.Open && !r.Proven() {
			switch {
			case r.Unstamped:
				state = "NOT PROVEN: no timestamp"
			case r.Late:
				state = "NOT PROVEN: the timestamp was obtained long after the file was closed"
			default:
				state = "NOT PROVEN: unknown timestamp service, see -tsa-ca"
			}
			if code == 0 {
				code = 2
			}
		}
		if len(r.Problems) > 0 {
			state, code = "FAILED", 1
		}
		fmt.Printf("%s  %d records  %s\n", r.File, r.Records, state)
		if !r.Closed.IsZero() {
			fmt.Printf("    closed    %s, SHA-256 %s\n", r.Closed.Format(time.RFC3339), r.SHA256)
		}
		if r.Stamp != nil {
			trust := "root certificate NOT in the trusted list"
			if r.Stamp.Trusted {
				trust = "trusted"
			}
			fmt.Printf("    timestamp %s by %s (%s)\n", r.Stamp.Time.Format(time.RFC3339), r.Stamp.Signer, trust)
		}
		for _, p := range r.Problems {
			fmt.Println("    " + p)
		}
	}
	if len(res) == 0 {
		fmt.Println("nothing to check")
	}
	return code
}

func keyPath() string {
	if p := os.Getenv("ARCHIVE_KEY_FILE"); p != "" {
		return p
	}
	return "/run/secrets/archive_key"
}
