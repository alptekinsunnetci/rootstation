package events

import (
	"bytes"
	"os"
	"testing"
	"time"
)

func TestSpoolReadResumeAndPrune(t *testing.T) {
	dir := t.TempDir()
	keep := time.Hour
	s, err := OpenSpool(dir, func() time.Duration { return keep }, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	s.segSize = 200
	for i := range 100 {
		s.Append(map[string]int{"i": i})
	}
	s.Close()
	var lines int
	var c Cursor
	for {
		b, next, err := s.Read(c, 1)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) == 0 {
			break
		}
		lines += bytes.Count(b, []byte("\n"))
		if c, err = ParseCursor(next.String()); err != nil {
			t.Fatal(err)
		}
	}
	if lines != 100 || len(s.segments()) < 3 {
		t.Fatalf("%d lines in %d segments", lines, len(s.segments()))
	}

	// After a restart the reader continues where it stopped.
	s2, _ := OpenSpool(dir, func() time.Duration { return keep }, nil, 0)
	s2.Append(map[string]int{"i": 100})
	s2.Close()
	if b, _, _ := s2.Read(c, 1<<20); string(b) != "{\"i\":100}\n" {
		t.Fatalf("%q", b)
	}

	if n := s2.Prune(time.Now()); n != 0 {
		t.Fatal("pruned fresh data")
	}
	if n := s2.Prune(time.Now().Add(2 * time.Hour)); n == 0 || len(s2.segments()) != 1 {
		t.Fatalf("pruned %d, left %d", n, len(s2.segments()))
	}
}

func TestSpoolIgnoresPartialLine(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenSpool(dir, nil, nil, 0)
	s.Append("x")
	s.Close()
	f, _ := os.OpenFile(s.path(s.segments()[0]), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString(`{"cut`)
	f.Close()
	if b, _, _ := s.Read(Cursor{}, 1<<20); string(b) != "\"x\"\n" {
		t.Fatalf("%q", b)
	}
}

func TestSpoolDeletesWhatAllConsumersRead(t *testing.T) {
	dir := t.TempDir()
	open := func() *Spool {
		s, err := OpenSpool(dir, func() time.Duration { return time.Hour }, func() []string { return []string{"a", "b"} }, 0)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for range 3 { // three segments, one per run
		s := open()
		s.Append("x")
		s.Close()
	}
	s := open()
	defer s.Close()
	segs := s.segments()
	s.Ack("a", Cursor{segs[2], 4})
	if s.Prune(time.Now()) != 0 {
		t.Fatal("deleted before b read it")
	}
	s.Ack("b", Cursor{segs[1], 4})
	s.Ack("b", Cursor{segs[0], 0}) // going back is ignored
	// The spool's own first cleanup may come before this one.
	if n := s.Prune(time.Now()); n > 1 || len(s.segments()) != 2 {
		t.Fatal(n, s.segments())
	}
}

func TestSpoolSizeLimit(t *testing.T) {
	s, _ := OpenSpool(t.TempDir(), nil, nil, 1000)
	for range 300 {
		s.Append("a&b<c>") // 9 bytes, not escaped
	}
	s.Close()
	if n := s.Backlog(); n != 999 || s.Dropped.Load() != 300-111 {
		t.Fatal(n, s.Dropped.Load())
	}
	if b, _, _ := s.Read(Cursor{}, 1<<20); !bytes.HasPrefix(b, []byte("\"a&b<c>\"\n")) {
		t.Fatalf("%q", b[:20])
	}
}

func TestSpoolCountsRecordsLostOnAFullDisk(t *testing.T) {
	old := createFile
	defer func() { createFile = old }()
	var calls int
	createFile = func(path string) (*os.File, error) {
		if calls++; calls == 1 {
			return os.OpenFile("/dev/full", os.O_WRONLY, 0)
		}
		return old(path)
	}
	s, _ := OpenSpool(t.TempDir(), nil, nil, 0)
	for range 10 {
		s.Append("lost")
	}
	for s.WriteFails.Load() == 0 {
		time.Sleep(10 * time.Millisecond)
	}
	s.Append("kept")
	s.Close()
	if b, _, _ := s.Read(Cursor{}, 1<<20); string(b) != "\"kept\"\n" || s.Dropped.Load() != 10 {
		t.Fatalf("%q, %d dropped", b, s.Dropped.Load())
	}
}

// The clock was wrong when the last records were written and confirmed.
func TestSpoolAfterTheClockWasSetBack(t *testing.T) {
	dir := t.TempDir()
	all := func() []string { return []string{"panel"} }
	ahead := time.Now().Add(3 * time.Hour).UnixNano()
	s, _ := OpenSpool(dir, func() time.Duration { return time.Hour }, all, 0)
	s.Close()
	if err := s.Ack("panel", Cursor{ahead, 500}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		s, _ = OpenSpool(dir, func() time.Duration { return time.Hour }, all, 0)
		s.Append("x")
		s.Close()
	}
	s, _ = OpenSpool(dir, func() time.Duration { return time.Hour }, all, 0)
	defer s.Close()
	c, n := Cursor{ahead, 500}, 0
	for {
		b, next, err := s.Read(c, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if len(b) == 0 {
			break
		}
		n, c = n+bytes.Count(b, []byte("\n")), next
	}
	if n != 2 {
		t.Fatalf("%d of 2 records arrived", n)
	}
}

func TestSpoolKeepsRoomForImportantRecords(t *testing.T) {
	s, _ := OpenSpool(t.TempDir(), nil, nil, 1000)
	for range 90 {
		s.Append("a&b<c>")
	}
	for end := time.Now().Add(5 * time.Second); !s.low.Load(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not low")
		}
	}
	s.AppendMinor("minor")
	s.Append("major")
	s.Close()
	if b, _, _ := s.Read(Cursor{}, 1<<20); bytes.Contains(b, []byte("minor")) || !bytes.Contains(b, []byte("major")) || s.Dropped.Load() != 1 {
		t.Fatalf("%q %d", b, s.Dropped.Load())
	}
}
