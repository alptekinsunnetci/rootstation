package backup

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"filippo.io/age"
)

// The file is an ordinary .tar.gz, encrypted with a passphrase in the format
// of the tool "age". What is inside equals the output of backup.sh, so
// restore.sh reads both.

// Suffix of the encrypted files.
const Suffix = ".tar.gz.age"

// Sources tells where the data is.
type Sources struct {
	DatabaseURL   string
	ClickHouseURL string
	Root          string // of the folders below; "/" outside of tests
	Engine        string // relative to Root, like the next ones
	Files         []string
	Archive       string
	Own           string            // key of this service, see key.go
	Configs       []string          // files that are copied under their own name
	Env           map[string]string // becomes the file .env of a restored installation
	WorkFactor    int               // of the passphrase; 0: the usual one, about a second per guess
}

// EnvNames are the settings of .env that a restored installation needs.
var EnvNames = []string{"COMPOSE_PROFILES", "COMPOSE_FILE", "IMAGE_PREFIX", "VERSION", "STREAM_DOMAIN", "PANEL_DOMAIN", "ACME_EMAIL", "SERVER_ID", "SETUP_CODE",
	"POSTGRES_PASSWORD", "CLICKHOUSE_PASSWORD", "CLICKHOUSE_VERSION", "ARCHIVE_TOKEN", "ARCHIVE_URL", "ARCHIVE_TIMEZONE", "NTP_SERVER", "PANEL_BIND",
	"SOURCE_CODE_URL", "MAX_ENCODERS", "BACKUP_DAYS", "BACKUP_DIR", "RECORD_DIR", "MAX_TRANSCODERS", "FORWARD_PRIVATE", "VIDEO_MEMORY"}

// create writes the backup called name to dir. locked runs its argument while
// nobody changes the statistics.
func (s *Sources) create(ctx context.Context, dir, name, passphrase string, step func(string), locked func(func() error) error) (size int64, err error) {
	tmp := filepath.Join(dir, ".tmp-"+name)
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return 0, err
	}
	defer os.RemoveAll(tmp)
	step("databases")
	if err := locked(func() error { return errors.Join(s.dumpPostgres(ctx, tmp), s.dumpClickHouse(ctx, tmp)) }); err != nil {
		return 0, err
	}
	step("files")
	if err := s.pack(ctx, filepath.Join(tmp, "files.tar"), s.Files, nil); err != nil {
		return 0, err
	}
	// Without the records on their way to the panel, which hold addresses.
	if err := s.pack(ctx, filepath.Join(tmp, "engine.tar"), []string{s.Engine}, []string{s.Engine + "/spool", s.Engine + "/known.json"}); err != nil {
		return 0, err
	}
	if list, err := os.ReadDir(filepath.Join(s.Root, s.Archive)); err == nil && len(list) > 0 {
		if err := s.pack(ctx, filepath.Join(tmp, "archive.tar"), []string{s.Archive}, nil); err != nil {
			return 0, err
		}
	}
	if s.Own != "" {
		if err := s.pack(ctx, filepath.Join(tmp, "backup.tar"), []string{s.Own}, nil); err != nil {
			return 0, err
		}
	}
	var env strings.Builder
	env.WriteString("# From a backup of rootStation Broadcast Server. Contains passwords.\n")
	for _, k := range EnvNames {
		if v := s.Env[k]; v != "" {
			if strings.ContainsAny(v, " #$\"\\") && !strings.Contains(v, "'") {
				v = "'" + v + "'"
			}
			fmt.Fprintf(&env, "%s=%s\n", k, v)
		}
	}
	if err := os.WriteFile(filepath.Join(tmp, "env"), []byte(env.String()), 0o600); err != nil {
		return 0, err
	}
	for _, f := range s.Configs {
		if b, err := os.ReadFile(f); err == nil {
			if err := os.WriteFile(filepath.Join(tmp, filepath.Base(f)), b, 0o600); err != nil {
				return 0, err
			}
		}
	}
	step("packing")
	part := filepath.Join(tmp, "out")
	if size, err = seal(ctx, part, tmp, name, passphrase, s.WorkFactor); err != nil {
		return 0, err
	}
	step("checking")
	if err := check(ctx, part, passphrase); err != nil {
		return 0, fmt.Errorf("the finished file cannot be read: %w", err)
	}
	return size, os.Rename(part, filepath.Join(dir, name+Suffix))
}

var password = regexp.MustCompile(`://[^@/\s]*@`)

func (s *Sources) dumpPostgres(ctx context.Context, dir string) error {
	u, err := url.Parse(s.DatabaseURL)
	if err != nil {
		return errors.New("DATABASE_URL is not valid")
	}
	pw, _ := u.User.Password()
	out := filepath.Join(dir, "postgres.sql")
	cmd := exec.CommandContext(ctx, "pg_dump", "-f", out)
	// Not as arguments, which other processes can read.
	cmd.Env = append(os.Environ(), "PGHOST="+u.Hostname(), "PGPORT="+cmpOr(u.Port(), "5432"), "PGUSER="+u.User.Username(), "PGPASSWORD="+pw, "PGDATABASE="+strings.Trim(u.Path, "/"))
	if msg, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("PostgreSQL: %v: %s", err, password.ReplaceAllString(string(bytes.TrimSpace(msg[:min(len(msg), 500)])), "://"))
	}
	return nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

var tableRE = regexp.MustCompile(`^[a-z0-9_]+$`)

func (s *Sources) dumpClickHouse(ctx context.Context, dir string) error {
	if s.ClickHouseURL == "" {
		return nil
	}
	dir = filepath.Join(dir, "clickhouse")
	if err := os.Mkdir(dir, 0o700); err != nil {
		return err
	}
	// Full addresses must not outlive their retention time, so not access_log.
	names := filepath.Join(dir, "names")
	if err := s.query(ctx, "SELECT name FROM system.tables WHERE database = currentDatabase() AND name != 'access_log' ORDER BY name FORMAT TSVRaw", names); err != nil {
		return err
	}
	list, err := os.ReadFile(names)
	if err != nil {
		return err
	}
	os.Remove(names)
	tables := strings.Fields(string(list))
	if len(tables) == 0 {
		return errors.New("ClickHouse: the statistics tables are missing")
	}
	for _, t := range tables {
		if !tableRE.MatchString(t) {
			return fmt.Errorf("ClickHouse: unexpected table %q", t)
		}
		if err := s.query(ctx, "SHOW CREATE TABLE "+t+" FORMAT TSVRaw", filepath.Join(dir, t+".sql")); err != nil {
			return err
		}
		if err := s.query(ctx, "SELECT * FROM "+t+" FORMAT Native", filepath.Join(dir, t+".native")); err != nil {
			return err
		}
	}
	return nil
}

// statistics is the uncompressed size of the tables in ClickHouse, 0 if unknown.
func (s *Sources) statistics(ctx context.Context) (n int64) {
	if s.ClickHouseURL == "" {
		return 0
	}
	f, err := os.CreateTemp("", "size")
	if err != nil {
		return 0
	}
	f.Close()
	os.Remove(f.Name())
	defer os.Remove(f.Name())
	if err := s.query(ctx, "SELECT sum(data_uncompressed_bytes) FROM system.parts WHERE active AND database = currentDatabase() FORMAT TSVRaw", f.Name()); err != nil {
		return 0
	}
	b, _ := os.ReadFile(f.Name())
	n, _ = strconv.ParseInt(string(bytes.TrimSpace(b)), 10, 64)
	return n
}

func (s *Sources) query(ctx context.Context, sql, file string) error {
	u, err := url.Parse(s.ClickHouseURL)
	if err != nil {
		return errors.New("CLICKHOUSE_URL is not valid")
	}
	// An error after the first rows would otherwise look like the end of the data.
	q := url.Values{"database": {strings.Trim(u.Path, "/")}, "wait_end_of_query": {"1"}, "http_write_exception_in_output_format": {"0"}}
	req, err := http.NewRequestWithContext(ctx, "POST", u.Scheme+"://"+u.Host+"/?"+q.Encode(), strings.NewReader(sql))
	if err != nil {
		return errors.New("CLICKHOUSE_URL is not valid")
	}
	pw, _ := u.User.Password()
	req.Header.Set("X-ClickHouse-User", u.User.Username())
	req.Header.Set("X-ClickHouse-Key", pw)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("ClickHouse: %w", err)
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 300))
		return fmt.Errorf("ClickHouse: %s", bytes.TrimSpace(b))
	}
	f, err := os.OpenFile(file, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r.Body)
	return errors.Join(err, f.Close())
}

// pack writes folders below the root to a tar file. The services go on
// working meanwhile: a file that disappears is left out, and one that grows is
// saved with the size it had.
func (s *Sources) pack(ctx context.Context, out string, folders, skip []string) error {
	f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := bufio.NewWriterSize(f, 1<<20)
	w := tar.NewWriter(buf)
	for _, folder := range folders {
		err := filepath.WalkDir(filepath.Join(s.Root, folder), func(p string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			rel, err := filepath.Rel(s.Root, p)
			if err != nil {
				return err
			}
			rel = filepath.ToSlash(rel)
			for _, x := range skip {
				if rel == x {
					if d.IsDir() {
						return filepath.SkipDir
					}
					return nil
				}
			}
			if strings.HasPrefix(d.Name(), ".tmp-") || !d.IsDir() && !d.Type().IsRegular() {
				return nil
			}
			return add(w, p, rel)
		})
		if err != nil {
			return err
		}
	}
	return errors.Join(w.Close(), buf.Flush(), f.Close())
}

// add copies one file or folder into w.
func add(w *tar.Writer, p, name string) error {
	f, err := os.Open(p)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	h, err := tar.FileInfoHeader(st, "")
	if err != nil {
		return err
	}
	if h.Name = name; st.IsDir() {
		h.Name += "/"
	}
	h.Uname, h.Gname, h.Format = "", "", tar.FormatPAX
	if err := w.WriteHeader(h); err != nil || st.IsDir() {
		return err
	}
	if _, err := io.CopyN(w, f, st.Size()); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// seal packs what is in dir under the folder name and encrypts it.
func seal(ctx context.Context, out, dir, name, passphrase string, workFactor int) (int64, error) {
	to, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return 0, err
	}
	if workFactor > 0 {
		to.SetWorkFactor(workFactor)
	}
	f, err := os.OpenFile(out, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	enc, err := age.Encrypt(f, to)
	if err != nil {
		return 0, err
	}
	z, err := gzip.NewWriterLevel(enc, gzip.BestSpeed)
	if err != nil {
		return 0, err
	}
	w := tar.NewWriter(z)
	err = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == out || ctx.Err() != nil {
			return errors.Join(err, ctx.Err())
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		return add(w, p, path.Join(name, filepath.ToSlash(rel)))
	})
	if err = errors.Join(err, w.Close(), z.Close(), enc.Close(), f.Sync()); err != nil {
		return 0, err
	}
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	return st.Size(), f.Close()
}

// Decrypt turns a backup file into the .tar.gz inside it.
func Decrypt(w io.Writer, r io.Reader, passphrase string) error {
	id, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return err
	}
	d, err := age.Decrypt(bufio.NewReaderSize(r, 1<<20), id)
	if err != nil {
		if errors.As(err, new(*age.NoIdentityMatchError)) {
			return errors.New("wrong passphrase, or not a backup file")
		}
		return err
	}
	_, err = io.Copy(w, d)
	return err
}

// check reads the whole file once, as a restore would.
func check(ctx context.Context, file, passphrase string) error {
	f, err := os.Open(file)
	if err != nil {
		return err
	}
	defer f.Close()
	pr, pw := io.Pipe()
	defer pr.Close()
	go func() { pw.CloseWithError(Decrypt(pw, f, passphrase)) }()
	z, err := gzip.NewReader(pr)
	if err != nil {
		return err
	}
	want := map[string]bool{"postgres.sql": false, "files.tar": false, "engine.tar": false, "env": false}
	complete := false
	for r := tar.NewReader(z); ; {
		h, err := r.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		base := path.Base(h.Name)
		if _, ok := want[base]; ok && h.Size > 0 {
			want[base] = true
		}
		var tail lastBytes
		if _, err := io.Copy(&tail, r); err != nil {
			return err
		}
		if base == "postgres.sql" {
			complete = strings.Contains(string(tail), "PostgreSQL database dump complete")
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if _, err := io.Copy(io.Discard, z); err != nil {
		return err
	}
	for name, ok := range want {
		if !ok {
			return fmt.Errorf("%s is missing", name)
		}
	}
	if !complete {
		return errors.New("the PostgreSQL dump is incomplete")
	}
	return nil
}

// lastBytes keeps the end of what is written to it.
type lastBytes []byte

func (l *lastBytes) Write(p []byte) (int, error) {
	const keep = 500
	*l = append(*l, p[max(len(p)-keep, 0):]...)
	*l = (*l)[max(len(*l)-keep, 0):]
	return len(p), nil
}

// used is the size of everything that would be saved, except the databases.
func (s *Sources) used() (n int64) {
	for _, folder := range append(append([]string{}, s.Files...), s.Archive) {
		filepath.WalkDir(filepath.Join(s.Root, folder), func(_ string, d fs.DirEntry, err error) error {
			if err == nil && d.Type().IsRegular() {
				if i, err := d.Info(); err == nil {
					n += i.Size()
				}
			}
			return nil
		})
	}
	return n
}

const day = 24 * time.Hour
