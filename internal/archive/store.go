// Package archive keeps the traffic records Turkish law no. 5651 asks hosting
// providers for: encrypted, in daily files, each with a checksum and a
// timestamp of an independent service.
package archive

import (
	"bufio"
	"bytes"
	"compress/flate"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/events"
)

const (
	magic    = "RSBS5651\x01"
	maxFrame = 64 << 20

	logSuffix      = ".log"  // encrypted records
	manifestSuffix = ".json" // checksums, exists once the file is closed
	stampSuffix    = ".tsr"  // RFC 3161 token over the manifest
)

var nameRE = regexp.MustCompile(`^(\d{6,})_\d{4}-\d{2}-\d{2}$`)

// Manifest describes a closed file. The timestamp covers its exact bytes.
type Manifest struct {
	Format     string    `json:"format"`
	File       string    `json:"file"`
	Opened     time.Time `json:"opened"`
	Closed     time.Time `json:"closed"`
	Records    int64     `json:"records"`
	Bytes      int64     `json:"bytes"`  // size of the records as text
	First      time.Time `json:"first"`  // earliest start of a record
	Last       time.Time `json:"last"`   // latest end of a record
	SHA256     string    `json:"sha256"` // of the records as text
	MerkleRoot string    `json:"merkle_root"`
	Previous   string    `json:"previous_manifest_sha256"` // chains the files
	// PreviousClosed shows later whether the file before was old enough to be deleted.
	PreviousClosed time.Time                `json:"previous_closed,omitzero"`
	Cursors        map[string]events.Cursor `json:"cursors"`
	StillOpen      []openConn               `json:"still_open,omitempty"` // connections that had not ended when the file was closed
}

// openConn points to the "open" record of a connection.
type openConn struct {
	ID   string `json:"id"`
	File string `json:"file"`
}

const manifestFormat = "rootstation-5651/1"

// frameHead precedes the records in each encrypted block. As the read
// position is stored together with the records, a crash neither loses nor
// repeats any.
type frameHead struct {
	Source string        `json:"source"`
	Cursor events.Cursor `json:"cursor"`
	At     time.Time     `json:"at"`
}

// Store is the archive directory. One process may write to it.
type Store struct {
	dir  string
	aead cipher.AEAD
	loc  *time.Location

	mu      sync.Mutex // guards the open file and everything below
	f       *os.File
	name    string
	size    int64
	frames  uint64
	opened  time.Time
	records int64
	last    time.Time
	cursors map[string]events.Cursor
	expired map[string]bool // files deleted at the end of their period since the start
}

// LoadKey reads the 32 byte key as raw bytes or 64 hex digits.
func LoadKey(path string) ([]byte, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) == 32 {
		return b, nil
	}
	k, err := hex.DecodeString(string(bytes.TrimSpace(b)))
	if err != nil || len(k) != 32 {
		return nil, fmt.Errorf("%s must hold 32 bytes or 64 hex digits", path)
	}
	return k, nil
}

// OpenStore opens dir and continues the file that was open last.
func OpenStore(dir string, key []byte, loc *time.Location) (*Store, error) {
	s, err := openRead(dir, key, loc)
	if err != nil {
		return nil, err
	}
	names, err := s.names()
	if err != nil {
		return nil, err
	}
	for i := len(names) - 1; i >= 0; i-- { // the newest readable manifest knows the last position
		if m, _, err := s.manifest(names[i]); err == nil {
			for k, c := range m.Cursors {
				s.cursors[k] = c
			}
			break
		}
	}
	if len(names) > 0 {
		last := names[len(names)-1]
		if _, err := os.Stat(s.path(last, manifestSuffix)); errors.Is(err, os.ErrNotExist) {
			err := s.resume(last)
			if errors.Is(err, errDamaged) {
				// Nothing is deleted or overwritten. New records go to a new
				// file, and checks report this one until somebody looks at it.
				slog.Error("archive: file damaged, continuing in a new one", "file", last, "err", err)
			} else if err != nil {
				return nil, fmt.Errorf("%s: %w", last, err)
			}
		}
	}
	return s, nil
}

func openRead(dir string, key []byte, loc *time.Location) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	g, err := cipher.NewGCM(b)
	if err != nil {
		return nil, err
	}
	return &Store{dir: dir, aead: g, loc: loc, cursors: map[string]events.Cursor{}, expired: map[string]bool{}}, nil
}

func (s *Store) path(name, suffix string) string { return filepath.Join(s.dir, name+suffix) }

// names lists the files, oldest first.
func (s *Store) names() ([]string, error) {
	list, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var out []string
	for _, e := range list {
		n := e.Name()
		for _, suf := range []string{logSuffix, manifestSuffix} {
			if b := n[:max(0, len(n)-len(suf))]; b+suf == n && nameRE.MatchString(b) && !seen[b] {
				seen[b] = true
				out = append(out, b)
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return seq(out[i]) < seq(out[j]) })
	return out, nil
}

func seq(name string) int64 {
	n, _ := strconv.ParseInt(nameRE.FindStringSubmatch(name)[1], 10, 64)
	return n
}

// Cursor is the position up to which records of source are safely stored.
func (s *Store) Cursor(source string) events.Cursor {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cursors[source]
}

// Append stores whole lines and the read position that follows them.
func (s *Store) Append(source string, lines []byte, next events.Cursor, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		if err := s.create(now); err != nil {
			return err
		}
	}
	head, err := json.Marshal(frameHead{source, next, now.UTC()})
	if err != nil {
		return err
	}
	var plain bytes.Buffer
	z, _ := flate.NewWriter(&plain, flate.DefaultCompression)
	z.Write(append(head, '\n'))
	z.Write(lines)
	z.Close()
	nonce := make([]byte, s.aead.NonceSize())
	rand.Read(nonce)
	ad := aad(s.name, s.frames)
	frame := blockHead(uint32(len(nonce)+plain.Len()+s.aead.Overhead()), ad)
	frame = s.aead.Seal(append(frame, nonce...), nonce, plain.Bytes(), ad)
	if _, err = s.f.Write(frame); err == nil {
		err = s.f.Sync()
	}
	if err != nil {
		// Leave no half block behind; the same records are sent again later.
		s.f.Truncate(s.size)
		s.f.Seek(s.size, io.SeekStart)
		return err
	}
	s.size += int64(len(frame))
	s.frames++
	s.records += int64(bytes.Count(lines, []byte{'\n'}))
	s.cursors[source], s.last = next, now
	return nil
}

func aad(name string, n uint64) []byte { return fmt.Appendf(nil, "%s|%d", name, n) }

const headSize = 8

// blockHead is the size of a block and a check of it. Without the check, a
// damaged size would look like a block that a crash left incomplete.
func blockHead(size uint32, ad []byte) []byte {
	b := binary.BigEndian.AppendUint32(nil, size)
	sum := sha256.Sum256(append(bytes.Clone(b), ad...))
	return append(b, sum[:headSize-4]...)
}

func (s *Store) create(now time.Time) error {
	names, err := s.names()
	if err != nil {
		return err
	}
	n := int64(1)
	if len(names) > 0 {
		n = seq(names[len(names)-1]) + 1
	}
	name := fmt.Sprintf("%06d_%s", n, now.In(s.loc).Format(time.DateOnly))
	f, err := os.OpenFile(s.path(name, logSuffix), os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(magic); err != nil {
		f.Close()
		os.Remove(f.Name())
		return err
	}
	syncDir(s.dir)
	s.f, s.name, s.size, s.frames, s.opened, s.records = f, name, int64(len(magic)), 0, now, 0
	return nil
}

func syncDir(dir string) {
	if d, err := os.Open(dir); err == nil {
		d.Sync()
		d.Close()
	}
}

// resume continues an open file and cuts off a block that a crash left incomplete.
func (s *Store) resume(name string) error {
	f, err := os.OpenFile(s.path(name, logSuffix), os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	size, frames := int64(len(magic)), uint64(0)
	s.records = 0
	err = s.scan(f, name, func(h frameHead, lines []byte, end int64) error {
		if frames == 0 {
			s.opened = h.At
		}
		s.cursors[h.Source], s.last = h.Cursor, h.At
		s.records += int64(bytes.Count(lines, []byte{'\n'}))
		size = end
		frames++
		return nil
	})
	if errors.Is(err, errPartial) {
		slog.Warn("archive: incomplete block removed after a crash", "file", name)
		if size == int64(len(magic)) {
			_, err = f.WriteAt([]byte(magic), 0) // the crash may have hit the very start
		} else {
			err = nil
		}
		if err == nil {
			err = f.Truncate(size)
		}
	}
	if err == nil {
		_, err = f.Seek(size, io.SeekStart)
	}
	if err != nil {
		f.Close()
		return err
	}
	if frames == 0 {
		s.opened = time.Now()
	}
	s.f, s.name, s.size, s.frames = f, name, size, frames
	return nil
}

var (
	errPartial = errors.New("file ends within a block")
	errDamaged = errors.New("damaged") // after at least one good block, so the key is right
)

// scan decrypts all blocks of a file.
func (s *Store) scan(r io.ReaderAt, name string, fn func(h frameHead, lines []byte, end int64) error) error {
	br := bufio.NewReaderSize(io.NewSectionReader(r, 0, 1<<62), 1<<20)
	head := make([]byte, len(magic))
	if _, err := io.ReadFull(br, head); err != nil {
		return errPartial
	}
	if string(head) != magic {
		return errors.New("not an archive file")
	}
	pos := int64(len(magic))
	for n := uint64(0); ; n++ {
		damaged := func(format string, a ...any) error {
			err := fmt.Errorf(format, a...)
			if n > 0 {
				err = fmt.Errorf("%w: %w", errDamaged, err)
			}
			return err
		}
		ad := aad(name, n)
		var l [headSize]byte
		if _, err := io.ReadFull(br, l[:]); err == io.EOF {
			return nil
		} else if err == io.ErrUnexpectedEOF {
			return errPartial
		} else if err != nil {
			return err
		}
		size := binary.BigEndian.Uint32(l[:])
		if size > maxFrame || int(size) < s.aead.NonceSize() || !bytes.Equal(l[:], blockHead(size, ad)) {
			return damaged("block %d is damaged", n)
		}
		b := make([]byte, size)
		if _, err := io.ReadFull(br, b); err == io.EOF || err == io.ErrUnexpectedEOF {
			return errPartial
		} else if err != nil {
			return err
		}
		ns := s.aead.NonceSize()
		plain, err := s.aead.Open(nil, b[:ns], b[ns:], ad)
		if err != nil {
			return damaged("block %d was changed or the key is wrong", n)
		}
		text, err := io.ReadAll(flate.NewReader(bytes.NewReader(plain)))
		if err != nil {
			return fmt.Errorf("block %d: %w", n, err)
		}
		first, lines, _ := bytes.Cut(text, []byte{'\n'})
		var h frameHead
		if err := json.Unmarshal(first, &h); err != nil {
			return fmt.Errorf("block %d: %w", n, err)
		}
		pos += headSize + int64(size)
		if err := fn(h, lines, pos); err != nil {
			return err
		}
	}
}

// summary is what a manifest says about the content of a file.
type summary struct {
	records, bytes int64
	first, last    time.Time
	oldest         time.Time // the earliest event, that is the beginning or end a record tells about
	sha256, root   string
	cursors        map[string]events.Cursor
}

// read goes through all records of a file. pick may be nil; when it returns
// a proof for a record, that proof is complete after read has returned.
func (s *Store) read(name string, pick func(line []byte, rec *events.Access) *proof) (*summary, error) {
	f, err := os.Open(s.path(name, logSuffix))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sum := &summary{cursors: map[string]events.Cursor{}}
	h := sha256.New()
	var t tree
	err = s.scan(f, name, func(head frameHead, lines []byte, _ int64) error {
		h.Write(lines)
		sum.bytes += int64(len(lines))
		sum.cursors[head.Source] = head.Cursor
		for line := range bytes.Lines(lines) {
			line = bytes.TrimSuffix(line, []byte{'\n'})
			var rec events.Access
			if err := json.Unmarshal(line, &rec); err != nil {
				slog.Warn("archive: record not readable", "file", name, "err", err)
			}
			end := rec.End
			if end.IsZero() {
				end = rec.Start
			}
			if !rec.Start.IsZero() && (sum.first.IsZero() || rec.Start.Before(sum.first)) {
				sum.first = rec.Start.UTC()
			}
			if end.After(sum.last) {
				sum.last = end.UTC()
			}
			if !end.IsZero() && (sum.oldest.IsZero() || end.Before(sum.oldest)) {
				sum.oldest = end.UTC()
			}
			var p *proof
			if pick != nil {
				p = pick(line, &rec)
			}
			t.add(line, p)
			sum.records++
		}
		return nil
	})
	sum.sha256, sum.root = hex.EncodeToString(h.Sum(nil)), t.root()
	return sum, err
}

func (s *Store) manifest(name string) (*Manifest, []byte, error) {
	b, err := os.ReadFile(s.path(name, manifestSuffix))
	if err != nil {
		return nil, nil, err
	}
	m := &Manifest{}
	if err := json.Unmarshal(b, m); err != nil {
		return nil, b, fmt.Errorf("manifest of %s: %w", name, err)
	}
	return m, b, nil
}

// OpenDay is the day of the open file, or "" when none is open.
func (s *Store) OpenDay() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return ""
	}
	return s.opened.In(s.loc).Format(time.DateOnly)
}

// Close finishes the open file: its checksum is computed and written.
func (s *Store) Close(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.f == nil {
		return nil
	}
	if s.records == 0 {
		return nil
	}
	names, err := s.names()
	if err != nil {
		return err
	}
	open := map[string]string{} // id -> file
	if n := len(names); n > 1 {
		if m, _, err := s.manifest(names[n-2]); err == nil {
			for _, c := range m.StillOpen {
				if nameRE.MatchString(c.File) && seq(c.File) >= seq(names[0]) { // else its record has expired
					open[c.ID] = c.File
				}
			}
		}
	}
	sum, err := s.read(s.name, func(_ []byte, a *events.Access) *proof {
		if a.Phase == "open" {
			open[a.ID] = s.name
		} else {
			delete(open, a.ID)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("closing %s: %w", s.name, err)
	}
	still := make([]openConn, 0, len(open))
	for id, f := range open {
		still = append(still, openConn{id, f})
	}
	sort.Slice(still, func(i, j int) bool { return still[i].ID < still[j].ID })
	prev, prevClosed := "", time.Time{}
	if n := len(names); n > 1 {
		m, b, err := s.manifest(names[n-2])
		if err != nil {
			slog.Error("archive: previous manifest unreadable, the chain has a gap", "err", err)
			prev = "unreadable"
		} else {
			prev, prevClosed = hexSHA(b), m.Closed
		}
	}
	for k, c := range s.cursors { // also sources without records today
		if _, ok := sum.cursors[k]; !ok {
			sum.cursors[k] = c
		}
	}
	b, err := json.MarshalIndent(Manifest{
		Format: manifestFormat, File: s.name, Opened: s.opened.UTC(), Closed: now.UTC(), Records: sum.records, Bytes: sum.bytes,
		First: sum.first, Last: sum.last, SHA256: sum.sha256, MerkleRoot: sum.root, Previous: prev, PreviousClosed: prevClosed, Cursors: sum.cursors, StillOpen: still,
	}, "", "  ")
	if err != nil {
		return err
	}
	if err := writeFile(s.path(s.name, manifestSuffix), append(b, '\n')); err != nil {
		return err
	}
	s.f.Close()
	s.f = nil
	return nil
}

func hexSHA(b []byte) string { h := sha256.Sum256(b); return hex.EncodeToString(h[:]) }

func writeFile(path string, b []byte) error {
	f, err := os.OpenFile(path+".tmp", os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	_, err = f.Write(b)
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(path+".tmp", path)
	}
	syncDir(filepath.Dir(path))
	return err
}

// Expire deletes closed files whose newest record is older than keep.
func (s *Store) Expire(now time.Time, keep time.Duration) (deleted []string, err error) {
	names, err := s.names()
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		m, _, err := s.manifest(n)
		if err != nil { // still open, or damaged: that is for a person to decide
			continue
		}
		newest := m.Last
		if m.Closed.After(newest) {
			newest = m.Closed
		}
		if now.Sub(newest) < keep {
			continue
		}
		s.mu.Lock()
		s.expired[n] = true
		s.mu.Unlock()
		for _, suf := range []string{logSuffix, stampSuffix, manifestSuffix} { // the manifest last, so a crash is made up for
			if err := os.Remove(s.path(n, suf)); err != nil && !errors.Is(err, os.ErrNotExist) {
				return deleted, err
			}
		}
		deleted = append(deleted, n)
	}
	return deleted, nil
}

func seal(s *Store, plain []byte) []byte {
	nonce := make([]byte, s.aead.NonceSize())
	rand.Read(nonce)
	return s.aead.Seal(nonce, nonce, plain, []byte("settings"))
}
