package archive

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/events"
)

func TestOldestFileDeletedTooEarly(t *testing.T) {
	t.Parallel()
	s, dir := closedArchive(t, nil, 3)
	for _, suf := range []string{logSuffix, manifestSuffix} {
		os.Remove(s.path("000001_2026-03-01", suf))
	}
	r, err := openRead(dir, testKey, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		now time.Time
		bad bool
	}{{day0.AddDate(0, 6, 0), true}, {day0.AddDate(1, 0, 5), false}} {
		res, err := r.Verify(nil, c.now)
		if err != nil || (len(res[0].Problems) > 0) != c.bad {
			t.Fatalf("%v: %+v %v", c.now, res[0], err)
		}
	}
}

func TestLateOrUnknownStampIsNotProof(t *testing.T) {
	t.Parallel()
	tsa := newTSA(t)
	_, dir := closedArchive(t, tsa, 1) // closed in March 2026, stamped now
	res, err := VerifyDir(dir, testKey, tsa.roots)
	if err != nil || !res[0].Late || res[0].Proven() {
		t.Fatalf("%+v %v", res, err)
	}
	dir = t.TempDir()
	s, _ := OpenStore(dir, testKey, time.UTC)
	fill(t, s, 0, 5, time.Now())
	s.Close(time.Now())
	names, _ := s.names()
	_, raw, _ := s.manifest(names[0])
	tok, err := requestStamp(t.Context(), tsa.URL, "hesap", "parola", raw)
	if err != nil {
		t.Fatal(err)
	}
	os.WriteFile(s.path(names[0], stampSuffix), tok, 0o600)
	if res, _ := VerifyDir(dir, testKey, tsa.roots); !res[0].Proven() {
		t.Fatalf("%+v", res)
	}
	if res, _ := VerifyDir(dir, testKey, nil); res[0].Proven() || len(res[0].Problems) > 0 {
		t.Fatalf("a stamp of an unknown service counts as proof: %+v", res)
	}
}

// A connection belongs to every period during which it was open, no matter in
// which files its beginning and its end were recorded.
func TestExportFindsLongConnections(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := OpenStore(dir, testKey, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	off := int64(0)
	put := func(id, phase string, start, end, now time.Time) {
		b, _ := json.Marshal(events.Access{ServerID: "s1", ID: id, Phase: phase, Service: "source", SrcIP: "203.0.113.7", Start: start, End: end, Method: "PUT", URL: "/a/b"})
		off++
		if err := s.Append("", append(b, '\n'), events.Cursor{Seg: 1, Off: off}, now); err != nil {
			t.Fatal(err)
		}
	}
	day := func(n int) time.Time { return day0.AddDate(0, 0, n) }
	none := time.Time{}
	put("ended", "open", day(0), none, day(0))
	put("long", "open", day(0), none, day(0))
	put("ended", "close", day(0), day(0).Add(time.Hour), day(0))
	s.Close(day(0).Add(12 * time.Hour))
	put("short", "open", day(1), none, day(1))
	s.Close(day(1).Add(12 * time.Hour))
	put("x2", "close", day(2), day(2).Add(time.Minute), day(2))
	s.Close(day(2).Add(12 * time.Hour))
	put("short", "close", day(1), day(3), day(3))
	s.Close(day(3).Add(12 * time.Hour))
	put("long", "close", day(0), day(4), day(4))
	s.Close(day(4).Add(12 * time.Hour))

	ids := func(q Query) string {
		var b bytes.Buffer
		n, err := s.Export(&b, q, day(5))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := VerifyExport(bytes.NewReader(b.Bytes()), int64(b.Len()), nil); err != nil {
			t.Fatal(err)
		}
		z, _ := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
		f, _ := z.Open(recordsFile)
		all, _ := io.ReadAll(f)
		out := []string{}
		for l := range bytes.Lines(all) {
			var a events.Access
			json.Unmarshal(l, &a)
			out = append(out, a.ID+":"+a.Phase)
		}
		if n != len(out) {
			t.Fatal(n, out)
		}
		return strings.Join(out, " ")
	}
	for _, c := range []struct {
		from, to time.Time
		want     string
	}{
		{day(2), day(2).Add(6 * time.Hour), "long:open short:open x2:close short:close long:close"},
		{day(0).Add(2 * time.Hour), day(0).Add(3 * time.Hour), "long:open long:close"},
		{day(3).Add(time.Hour), day(3).Add(2 * time.Hour), "long:open long:close"},
		{day(4).Add(time.Hour), day(4).Add(2 * time.Hour), ""},
		{day(9), day(10), ""},
	} {
		if got := ids(Query{From: c.from, To: c.to}); got != c.want {
			t.Errorf("%v to %v:\n got  %s\n want %s", c.from, c.to, got, c.want)
		}
	}
}

func TestPackageWithDuplicatesIsRefused(t *testing.T) {
	t.Parallel()
	s, _ := closedArchive(t, nil, 1)
	var b bytes.Buffer
	if _, err := s.Export(&b, Query{day0.Add(-time.Hour), day0.Add(5 * time.Hour), "203.0.113.5"}, day0); err != nil {
		t.Fatal(err)
	}
	z, _ := zip.NewReader(bytes.NewReader(b.Bytes()), int64(b.Len()))
	build := func(change func(name string, c []byte) []byte, extra map[string]string) error {
		var out bytes.Buffer
		w := zip.NewWriter(&out)
		for _, f := range z.File {
			rc, _ := f.Open()
			c, _ := io.ReadAll(rc)
			o, _ := w.Create(f.Name)
			o.Write(change(f.Name, c))
		}
		for n, c := range extra {
			o, _ := w.Create(n)
			fmt.Fprint(o, c)
		}
		w.Close()
		_, err := VerifyExport(bytes.NewReader(out.Bytes()), int64(out.Len()), nil)
		return err
	}
	same := func(_ string, c []byte) []byte { return c }
	if err := build(same, nil); err != nil {
		t.Fatal(err)
	}
	if build(same, map[string]string{csvFile: "sahte"}) == nil || build(same, map[string]string{"baska.txt": "x"}) == nil {
		t.Fatal("a repeated or unknown file was accepted")
	}
	index := false
	twice := func(name string, c []byte) []byte {
		switch name {
		case recordsFile, proofsFile:
			d := bytes.Clone(c)
			if name == proofsFile && index { // the number is only a remark, the path decides
				d = regexp.MustCompile(`"index":\d`).ReplaceAll(d, []byte(`"index":9`))
			}
			return append(c, d...)
		case csvFile:
			head, rows, _ := bytes.Cut(c, []byte("\n"))
			return append(append(append(head, '\n'), rows...), rows...)
		}
		return c
	}
	if err := build(twice, nil); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatal("repeated records were accepted", err)
	}
	index = true
	if err := build(twice, nil); err == nil || !strings.Contains(err.Error(), "twice") {
		t.Fatal("repeated records with another number were accepted", err)
	}
}

// Somebody with the key and access to the timestamp service rewrites an old
// file. The time of closing is then theirs, too, so it must not count.
func TestRewrittenOldFileIsNotProven(t *testing.T) {
	t.Parallel()
	tsa := newTSA(t)
	now := time.Now()
	old := now.AddDate(0, -9, 0)
	for name, c := range map[string]struct{ day, events time.Time }{
		"old name":     {old, old},
		"new name":     {now, old}, // the events still show their age
		"after a week": {now, now.AddDate(0, 0, -7)},
	} {
		dir := t.TempDir()
		s, err := OpenStore(dir, testKey, time.UTC)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.Append("", record(1, "203.0.113.5", c.events), events.Cursor{Seg: 1, Off: 1}, c.day); err != nil {
			t.Fatal(err)
		}
		s.Close(now)
		names, _ := s.names()
		_, raw, _ := s.manifest(names[0])
		tok, err := requestStamp(t.Context(), tsa.URL, "hesap", "parola", raw)
		if err != nil {
			t.Fatal(err)
		}
		os.WriteFile(s.path(names[0], stampSuffix), tok, 0o600)
		if res, err := VerifyDir(dir, testKey, tsa.roots); err != nil || res[0].Proven() || !res[0].Late || len(res[0].Problems) > 0 {
			t.Errorf("%s: %+v %v", name, res, err)
		}
		var b bytes.Buffer
		if n, err := s.Export(&b, Query{From: old.AddDate(0, 0, -1), To: now}, now); err != nil || n != 1 {
			t.Fatal(n, err)
		}
		if res, err := VerifyExport(bytes.NewReader(b.Bytes()), int64(b.Len()), tsa.roots); err != nil || res[0].Proven() || !res[0].Late {
			t.Errorf("%s, package: %+v %v", name, res, err)
		}
	}
}

// Damage in the file that is being written must never be taken for a crash:
// nothing is cut off, and recording goes on in a new file.
func TestDamagedOpenFileIsKept(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := OpenStore(dir, testKey, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	var ends []int64
	for i := range 7 {
		if err := s.Append("", record(i, "203.0.113.5", day0), events.Cursor{Seg: 1, Off: int64(i + 1)}, day0); err != nil {
			t.Fatal(err)
		}
		ends = append(ends, s.size)
	}
	name := s.name
	if res, err := s.Verify(nil, day0); err != nil || res[0].Records != 7 || !res[0].Open {
		t.Fatalf("the file being written: %+v %v", res, err)
	}
	s.f.Close()
	good, err := os.ReadFile(s.path(name, logSuffix))
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range []int64{ends[2], ends[2] + 1, ends[2] + 3, ends[2] + 5, ends[2] + 30} { // size, its check, content
		b := bytes.Clone(good)
		b[at] ^= 1
		os.WriteFile(s.path(name, logSuffix), b, 0o600)
		r, err := OpenStore(dir, testKey, time.UTC)
		if err != nil {
			t.Fatal(at, err)
		}
		if c := r.Cursor(""); c.Off != 3 {
			t.Fatal("position", c)
		}
		if err := r.Append("", record(9, "203.0.113.5", day0), events.Cursor{Seg: 1, Off: 9}, day0); err != nil {
			t.Fatal(err)
		}
		r.Close(day0)
		if now, _ := os.ReadFile(s.path(name, logSuffix)); !bytes.Equal(now, b) {
			t.Fatal("the damaged file was changed")
		}
		res, err := r.Verify(nil, day0)
		if err != nil || len(res) != 2 || len(res[0].Problems) == 0 || res[1].Records != 1 {
			t.Fatalf("%d: %+v %v", at, res, err)
		}
		names, _ := r.names()
		os.Remove(r.path(names[1], logSuffix))
		os.Remove(r.path(names[1], manifestSuffix))
	}
	b := bytes.Clone(good)
	b[len(magic)] ^= 1
	os.WriteFile(s.path(name, logSuffix), b, 0o600)
	if _, err := OpenStore(dir, testKey, time.UTC); err == nil {
		t.Fatal("nothing shows that the key is right, but the archive was opened")
	}
}

func TestPauseIsNotAnEarlyDeletion(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s, err := OpenStore(dir, testKey, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	for i, day := range []int{0, 60, 61} { // switched off for two months
		at := day0.AddDate(0, 0, day)
		if err := s.Append("", record(i, "203.0.113.5", at), events.Cursor{Seg: 1, Off: int64(i + 1)}, at); err != nil {
			t.Fatal(err)
		}
		s.Close(at.Add(time.Hour))
	}
	now := day0.AddDate(0, 0, 366)
	if gone, err := s.Expire(now, MinRetention); err != nil || len(gone) != 1 {
		t.Fatal(gone, err)
	}
	res, err := s.Verify(nil, now)
	if err != nil || len(res) != 2 || len(res[0].Problems) > 0 {
		t.Fatalf("%+v %v", res, err)
	}
	r, _ := openRead(dir, testKey, time.UTC)
	os.Remove(r.path(res[0].File, logSuffix))
	os.Remove(r.path(res[0].File, manifestSuffix))
	if res, _ := r.Verify(nil, now); len(res) != 1 || len(res[0].Problems) == 0 {
		t.Fatalf("early deletion not noticed: %+v", res)
	}
}
