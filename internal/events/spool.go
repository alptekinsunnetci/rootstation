// Package events stores event records on local disk until consumers fetch them,
// so that a stopped database or panel never affects the stream.
package events

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const segmentSuffix = ".jsonl"

// Spool is an append-only log of JSON lines, split into segment files.
type Spool struct {
	dir       string
	segSize   int64
	segAge    time.Duration
	maxBytes  int64                // of all segments together; 0: no limit
	Retention func() time.Duration // segments older than this are deleted
	// Consumers lists who must read every record. Once all have confirmed a
	// segment it is deleted early. With none, only Retention applies.
	Consumers  func() []string
	Dropped    atomic.Int64
	WriteFails atomic.Int64

	used int64       // bytes on disk, only for run
	last int64       // highest segment id ever used, only for run
	low  atomic.Bool // little room is left

	in   chan []byte
	quit chan struct{}
	done chan struct{}

	mu  sync.Mutex // guards the current segment id for readers
	cur int64
	end int64

	ackMu sync.Mutex
	acks  map[string]Cursor
}

// Cursor is a position in a spool.
type Cursor struct {
	Seg int64 `json:"seg"`
	Off int64 `json:"off"`
}

func (c Cursor) String() string { return fmt.Sprintf("%d:%d", c.Seg, c.Off) }

func ParseCursor(s string) (c Cursor, err error) {
	if s == "" {
		return c, nil
	}
	a, b, ok := strings.Cut(s, ":")
	if !ok {
		return c, errors.New("bad cursor")
	}
	if c.Seg, err = strconv.ParseInt(a, 10, 64); err != nil {
		return c, errors.New("bad cursor")
	}
	if c.Off, err = strconv.ParseInt(b, 10, 64); err != nil || c.Off < 0 {
		return c, errors.New("bad cursor")
	}
	return c, nil
}

// OpenSpool starts writing to dir. Both functions may be nil. When the files
// reach maxBytes, new records are dropped and counted: a stopped consumer must
// not fill the disk.
func OpenSpool(dir string, retention func() time.Duration, consumers func() []string, maxBytes int64) (*Spool, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	s := &Spool{
		dir: dir, segSize: 16 << 20, segAge: time.Hour, Retention: retention, Consumers: consumers, maxBytes: maxBytes,
		in: make(chan []byte, 65536), quit: make(chan struct{}), done: make(chan struct{}),
	}
	s.acks = map[string]Cursor{}
	if b, err := os.ReadFile(filepath.Join(dir, "acks.json")); err == nil {
		if err := json.Unmarshal(b, &s.acks); err != nil {
			slog.Warn("event positions unreadable, consumers start over", "dir", dir, "err", err)
		}
	}
	// The ids are times, but the clock may have been set back since. A new
	// segment before a confirmed position would never be read.
	for _, seg := range s.segments() {
		s.last = max(s.last, seg)
	}
	for _, c := range s.acks {
		s.last = max(s.last, c.Seg)
	}
	go s.run()
	return s, nil
}

// Append queues v. It never blocks: if the disk cannot keep up, records are
// dropped and counted rather than slowing the stream down.
func (s *Spool) Append(v any) {
	var b bytes.Buffer
	enc := json.NewEncoder(&b) // ends the line
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		slog.Error("event not encodable", "err", err)
		return
	}
	select {
	case s.in <- b.Bytes():
	default:
		s.Dropped.Add(1)
	}
}

// AppendMinor is Append for records that must not take the last fifth of the
// space from more important ones.
func (s *Spool) AppendMinor(v any) {
	if s.low.Load() {
		s.Dropped.Add(1)
		return
	}
	s.Append(v)
}

// Close writes out what is queued.
func (s *Spool) Close() {
	close(s.quit)
	<-s.done
}

// createFile is replaced in tests.
var createFile = func(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
}

func (s *Spool) path(seg int64) string {
	return filepath.Join(s.dir, fmt.Sprintf("%020d%s", seg, segmentSuffix))
}

func (s *Spool) run() {
	defer close(s.done)
	var f *os.File
	var w *bufio.Writer
	var opened time.Time
	var size, done int64 // written and safely in the file
	var waiting int64    // records in the buffer
	broken, full := false, false
	fail := func(err error) {
		s.WriteFails.Add(1)
		if !broken {
			slog.Error("event spool write failed", "dir", s.dir, "err", err)
		}
		broken = true
		s.Dropped.Add(waiting)
		waiting = 0
		if f != nil {
			f.Truncate(done) // no half line in front of the next record
			f.Close()
			f = nil
		}
	}
	flush := func() {
		if f == nil {
			return
		}
		if err := w.Flush(); err != nil {
			fail(err)
			return
		}
		if waiting > 0 && broken {
			slog.Info("event spool works again", "dir", s.dir)
			broken = false
		}
		done, waiting = size, 0
		s.mu.Lock()
		s.end = size
		s.mu.Unlock()
	}
	closeSeg := func() {
		if flush(); f != nil {
			f.Close()
			f = nil
		}
	}
	defer closeSeg()
	write := func(b []byte) {
		if f != nil && (size >= s.segSize || time.Since(opened) >= s.segAge) {
			closeSeg()
		}
		if over := s.maxBytes > 0 && s.used+int64(len(b)) > s.maxBytes; over != full {
			if full = over; over {
				slog.Error("event files have reached their size limit, new records are lost", "dir", s.dir, "bytes", s.used)
			} else {
				slog.Info("event files are below their size limit again", "dir", s.dir)
			}
		}
		if full {
			s.Dropped.Add(1)
			return
		}
		if f == nil {
			seg := max(time.Now().UnixNano(), s.last+1)
			nf, err := createFile(s.path(seg))
			if err != nil {
				fail(err)
				s.Dropped.Add(1)
				return
			}
			s.last = seg
			f, w, opened, size, done = nf, bufio.NewWriterSize(nf, 64<<10), time.Now(), 0, 0
			s.mu.Lock()
			s.cur, s.end = seg, 0
			s.mu.Unlock()
		}
		waiting++
		if _, err := w.Write(b); err != nil {
			fail(err)
			return
		}
		size += int64(len(b))
		s.used += int64(len(b))
	}
	measure := func() {
		s.used = s.Backlog()
		s.low.Store(s.maxBytes > 0 && s.used > s.maxBytes/5*4)
	}
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	prune := time.NewTicker(time.Minute)
	defer prune.Stop()
	s.Prune(time.Now())
	measure()
	for {
		select {
		case b := <-s.in:
			write(b)
		case <-tick.C:
			flush()
			s.low.Store(s.maxBytes > 0 && s.used > s.maxBytes/5*4)
		case now := <-prune.C:
			s.Prune(now)
			flush()
			measure()
		case <-s.quit:
			for {
				select {
				case b := <-s.in:
					write(b)
					continue
				default:
				}
				flush()
				return
			}
		}
	}
}

func (s *Spool) segments() []int64 {
	names, _ := os.ReadDir(s.dir)
	var out []int64
	for _, n := range names {
		if v, err := strconv.ParseInt(strings.TrimSuffix(n.Name(), segmentSuffix), 10, 64); err == nil {
			out = append(out, v)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Ack confirms that consumer has safely stored everything before c.
func (s *Spool) Ack(consumer string, c Cursor) error {
	s.ackMu.Lock()
	defer s.ackMu.Unlock()
	if old := s.acks[consumer]; c.Seg < old.Seg || c.Seg == old.Seg && c.Off <= old.Off {
		return nil
	}
	s.acks[consumer] = c
	b, err := json.Marshal(s.acks)
	if err != nil {
		return err
	}
	tmp := filepath.Join(s.dir, "acks.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(s.dir, "acks.json"))
}

// consumed reports whether every consumer has moved past the segment.
func (s *Spool) consumed(seg int64) bool {
	if s.Consumers == nil {
		return false
	}
	list := s.Consumers()
	s.ackMu.Lock()
	defer s.ackMu.Unlock()
	for _, c := range list {
		if s.acks[c].Seg <= seg {
			return false
		}
	}
	return len(list) > 0
}

// Unread is the number of bytes consumer has not confirmed yet.
func (s *Spool) Unread(consumer string) (n int64) {
	s.ackMu.Lock()
	c := s.acks[consumer]
	s.ackMu.Unlock()
	for _, seg := range s.segments() {
		st, err := os.Stat(s.path(seg))
		if err != nil || seg < c.Seg {
			continue
		}
		if n += st.Size(); seg == c.Seg {
			n -= c.Off
		}
	}
	return max(n, 0)
}

// Backlog is the number of bytes on disk.
func (s *Spool) Backlog() (n int64) {
	for _, seg := range s.segments() {
		if st, err := os.Stat(s.path(seg)); err == nil {
			n += st.Size()
		}
	}
	return n
}

// Prune deletes segments whose newest record is older than the retention time
// and segments that all consumers have read.
func (s *Spool) Prune(now time.Time) (deleted int) {
	if s.Retention == nil {
		return 0
	}
	keep := s.Retention()
	s.mu.Lock()
	cur := s.cur
	s.mu.Unlock()
	for _, seg := range s.segments() {
		if seg == cur {
			continue
		}
		st, err := os.Stat(s.path(seg))
		if err != nil || now.Sub(st.ModTime()) < keep && !s.consumed(seg) {
			continue
		}
		if err := os.Remove(s.path(seg)); err != nil {
			slog.Error("event segment not deleted", "seg", seg, "err", err)
			continue
		}
		deleted++
	}
	return deleted
}

// Read returns whole lines after c, up to about limit bytes, and the cursor
// for the next call. An empty result means there is nothing new.
func (s *Spool) Read(c Cursor, limit int) ([]byte, Cursor, error) {
	for _, seg := range s.segments() {
		if seg < c.Seg {
			continue
		}
		off := int64(0)
		if seg == c.Seg {
			off = c.Off
		}
		b, err := s.readSeg(seg, off, limit)
		if err != nil {
			return nil, c, err
		}
		if len(b) > 0 {
			return b, Cursor{seg, off + int64(len(b))}, nil
		}
		s.mu.Lock()
		open := seg == s.cur
		s.mu.Unlock()
		if open {
			return nil, Cursor{seg, off}, nil
		}
	}
	return nil, c, nil
}

func (s *Spool) readSeg(seg, off int64, limit int) ([]byte, error) {
	f, err := os.Open(s.path(seg))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil // pruned meanwhile
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.NewSectionReader(f, off, int64(max(limit, 64<<10))))
	if err != nil {
		return nil, err
	}
	// A crash can leave a partial last line; never hand it out.
	return b[:bytes.LastIndexByte(b, '\n')+1], nil
}
