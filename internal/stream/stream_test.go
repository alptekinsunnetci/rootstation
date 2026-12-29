package stream

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
)

func synthChunk(tag uint16, from uint32, frames int) *Chunk {
	c := Chunker{Target: time.Hour}
	for i := range frames {
		c.Add(audio.Frame{Data: audio.SynthFrame(audio.MP3, 128, tag, from+uint32(i)), Samples: 1152,
			Format: audio.Format{Codec: audio.MP3, SampleRate: 44100, Channels: 2}})
	}
	return c.Flush()
}

func TestRingConcurrentReaders(t *testing.T) {
	r := NewRing(16)
	const total = 5000
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			next, lags := uint64(0), 0
			for next < total {
				ch := r.Wait()
				c, lagged := r.Get(next)
				if lagged {
					lags++
					next = r.StartSeq(0)
					if next > 0 {
						next--
					}
					continue
				}
				if c == nil {
					<-ch
					continue
				}
				if c.Seq != next || c.Dur != time.Duration(next) {
					t.Errorf("read %d at %d", c.Seq, next)
					return
				}
				next++
			}
		})
	}
	for i := range total {
		r.Publish(&Chunk{Dur: time.Duration(i)})
	}
	wg.Wait()
}

func TestStartSeqMeasuresSeconds(t *testing.T) {
	r := NewRing(10)
	if r.StartSeq(time.Second) != 0 {
		t.Fatal("empty ring")
	}
	for range 100 {
		r.Publish(&Chunk{Dur: 500 * time.Millisecond})
	}
	if got := r.StartSeq(2 * time.Second); got != 96 {
		t.Fatalf("got %d", got)
	}
	if got := r.StartSeq(time.Hour); got != 91 {
		t.Fatalf("oldest: got %d", got)
	}
}

func TestListenerSeqMeasuresBytesToo(t *testing.T) {
	for _, x := range []struct {
		bytesPerSecond int
		want           time.Duration
	}{{40000, 4 * time.Second}, {16000, 4 * time.Second}, {8000, 6500 * time.Millisecond}, {2000, maxStart}} {
		r := NewRing(42)
		for range 100 {
			r.Publish(&Chunk{Dur: 500 * time.Millisecond, Data: make([]byte, x.bytesPerSecond/2)})
		}
		if got := time.Duration(r.Head()-r.ListenerSeq(4*time.Second)) * 500 * time.Millisecond; got != x.want {
			t.Errorf("%d bytes a second: %v", x.bytesPerSecond, got)
		}
	}
}

func TestTitles(t *testing.T) {
	b := NewTitle("Şebnem Ferah - Sil Baştan'; x", "").ICY()
	if len(b) != 1+int(b[0])*16 {
		t.Fatal("bad block length")
	}
	if s := strings.TrimRight(string(b[1:]), "\x00"); s != "StreamTitle='Şebnem Ferah - Sil Baştan' ; x';" {
		t.Fatalf("%q", s)
	}
	if got := DecodeText("\xDEebnem \xFD\xF0", "windows-1254"); got != "Şebnem ığ" {
		t.Fatalf("1254: %q", got)
	}
	if got := DecodeText("caf\xE9 \xD0", "windows-1252"); got != "café Ð" {
		t.Fatalf("1252: %q", got)
	}
	if got := DecodeText("Şarkı", "windows-1252"); got != "Şarkı" {
		t.Fatalf("utf-8 must win: %q", got)
	}
	if got := CleanText("a\r\nb"+strings.Repeat("ş", 1000), 9); got != "abşşş" {
		t.Fatalf("%q", got)
	}
	if n := len(NewTitle(strings.Repeat("';", 5000), strings.Repeat("';", 5000)).ICY()); n > 1+255*16 {
		t.Fatal(n)
	}
}

func fastOpts() Options {
	return Options{Hold: 200 * time.Millisecond, GiveUp: 600 * time.Millisecond, Stall: 150 * time.Millisecond, Burst: time.Second}
}

func waitState(t *testing.T, m *Mount, want State) {
	t.Helper()
	for end := time.Now().Add(3 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if m.State() == want {
			return
		}
	}
	t.Fatalf("state is %v, want %v", m.State(), want)
}

func newSource(id string) *Source { return &Source{ID: id, Kick: func() {}} }

// feed pushes audio until stop is closed.
func feed(m *Mount, s *Source, tag uint16) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		n := uint32(0)
		for {
			m.Push(s, synthChunk(tag, n, 2))
			n += 2
			select {
			case <-done:
				m.Detach(s)
				return
			case <-time.After(40 * time.Millisecond):
			}
		}
	})
	return func() { close(done); wg.Wait() }
}

func writeSynthFile(t *testing.T, tag uint16, frames int) string {
	path := filepath.Join(t.TempDir(), "backup.mp3")
	b := append([]byte("ID3\x04\x00\x00\x00\x00\x00\x05hello"), synthChunk(tag, 0, frames).Data...)
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestBackupStepsKeepProgram(t *testing.T) {
	file, err := OpenFile(writeSynthFile(t, 30, 50), 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	backup := NewMount("backup", fastOpts())
	defer backup.Close()
	o := fastOpts()
	o.Backup, o.File, o.FileTitle = backup, file, "Yedek"
	m := NewMount("main", o)
	defer m.Close()

	src := newSource("a")
	if err := m.Attach(src); err != nil {
		t.Fatal(err)
	}
	stop := feed(m, src, 10)
	waitState(t, m, Live)
	prog := m.Program()

	stop()
	waitState(t, m, Hold)
	waitState(t, m, BackupFile)
	time.Sleep(20 * time.Millisecond) // the first chunk follows the state
	if m.Title().Text != "Yedek" {
		t.Fatal("file title missing")
	}

	bs := newSource("b")
	backup.Attach(bs)
	stopBackup := feed(backup, bs, 20)
	waitState(t, m, BackupMount) // a live backup mount beats the file

	src2 := newSource("c")
	m.Attach(src2)
	stop2 := feed(m, src2, 11)
	waitState(t, m, Live)
	stop2()
	waitState(t, m, BackupMount)
	stopBackup()
	waitState(t, m, BackupFile)

	if m.Program() != prog {
		t.Fatal("listeners were dropped")
	}
	// Tags must appear in the order the origins were on air.
	var order []uint16
	for seq := prog.Ring.StartSeq(time.Hour); seq < prog.Ring.Head(); seq++ {
		c, _ := prog.Ring.Get(seq)
		if c == nil {
			continue
		}
		tag, _, ok := audio.SynthInfo(audio.MP3, c.Data)
		if !ok {
			t.Fatal("chunk does not start with a frame")
		}
		if len(order) == 0 || order[len(order)-1] != tag {
			if len(order) > 0 && !c.Disc {
				t.Error("switch not marked as discontinuity")
			}
			order = append(order, tag)
		}
	}
	if last := order[len(order)-1]; last != 30 {
		t.Fatalf("order %v", order)
	}
}

func TestNoBackupGivesUp(t *testing.T) {
	m := NewMount("m", fastOpts())
	defer m.Close()
	s := newSource("a")
	m.Attach(s)
	stop := feed(m, s, 1)
	waitState(t, m, Live)
	p := m.Program()
	stop()
	at := time.Now()
	<-p.Done
	if d := time.Since(at); d < 500*time.Millisecond || p.Reason() != EndSourceLost {
		t.Fatalf("after %v reason %q", d, p.Reason())
	}
	waitState(t, m, Idle) // follows a moment after the listeners are told
}

func TestStalledSourceTriggersHoldAndCanResume(t *testing.T) {
	m := NewMount("m", fastOpts())
	defer m.Close()
	s := newSource("a")
	m.Attach(s)
	m.Push(s, synthChunk(1, 0, 5))
	p := m.Program()
	waitState(t, m, Hold)
	m.Push(s, synthChunk(1, 5, 5))
	if m.State() != Live || m.Program() != p {
		t.Fatal("did not resume")
	}
	if c, _ := p.Ring.Get(1); c.Disc {
		t.Fatal("same source must not be a discontinuity")
	}
}

func TestFormatMismatchIgnoresBackup(t *testing.T) {
	path := filepath.Join(t.TempDir(), "b.aac")
	var b bytes.Buffer
	for i := range uint32(50) {
		b.Write(audio.SynthFrame(audio.AAC, 128, 1, i))
	}
	os.WriteFile(path, b.Bytes(), 0o600)
	f, err := OpenFile(path, 100*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.Format.Codec != audio.AAC {
		t.Fatal(f.Format)
	}
	o := fastOpts()
	o.File = f
	m := NewMount("m", o)
	defer m.Close()
	s := newSource("a")
	m.Attach(s)
	stop := feed(m, s, 1)
	waitState(t, m, Live)
	p := m.Program()
	stop()
	<-p.Done
	waitState(t, m, BackupFile) // new listeners may use the AAC file
	if m.Program().Format.Codec != audio.AAC {
		t.Fatal("wrong format")
	}
}

func TestSecondSourceRefused(t *testing.T) {
	m := NewMount("m", fastOpts())
	defer m.Close()
	a, b := newSource("a"), newSource("b")
	if m.Attach(a) != nil || m.Attach(b) != ErrMountInUse {
		t.Fatal("second source accepted")
	}
	a.last.Store(time.Now().Add(-5 * time.Second).UnixNano())
	if m.Attach(b) != nil || m.Push(a, synthChunk(1, 0, 1)) {
		t.Fatal("quiet source not replaced")
	}
}

func TestNewBroadcastDoesNotRepeatTheOld(t *testing.T) {
	h := NewHLS()
	o := fastOpts()
	o.HLS = h
	m := NewMount("a", o)
	defer m.Close()
	n := uint32(0)
	push := func(tag uint16, chunks int) {
		s := newSource("s")
		if err := m.Attach(s); err != nil {
			t.Fatal(err)
		}
		for range chunks {
			m.Push(s, synthChunk(tag, n, 20))
			n += 20
		}
		m.Detach(s)
	}
	push(1, 60)
	old := h.Playlist()
	if len(old.Segments) < 4 {
		t.Fatal(len(old.Segments))
	}
	waitState(t, m, Idle)
	if p := h.Playlist(); len(p.Segments) != 0 {
		t.Fatal("segments of the ended broadcast are still listed")
	}
	push(2, 30)
	p := h.Playlist()
	if len(p.Segments) < 2 || !p.Segments[0].Disc || p.Segments[1].Disc || p.Segments[0].Seq <= old.Segments[len(old.Segments)-1].Seq {
		t.Fatalf("%+v", p.Segments)
	}
	if tag, _ := frames(t, p.Segments[0]); tag != 2 {
		t.Fatal("old audio in the new broadcast")
	}
	if c, _ := m.Program().Ring.Get(0); !c.Disc {
		t.Fatal("other servers do not learn about the break")
	}
}
