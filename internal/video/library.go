package video

import (
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/config"
)

// Recordings lie in one folder per station. Each has three files: the picture
// and sound as MP4 (.mp4), where its segments are (.idx), and what is known
// about it (.json).

const (
	indexSize  = 24      // bytes for a segment in the .idx file
	maxTitle   = 200     // characters
	reserve    = 5 << 30 // bytes of the disk that recordings leave free
	lostAfter  = 7 * 24 * time.Hour
	lostMarker = ".no-station" // file that remembers since when
)

var recordingRE = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)

// recording is kept as JSON. Fields without a tag are not.
type recording struct {
	ID      string    `json:"id"`
	Station string    `json:"station"`
	Title   string    `json:"title"`
	Public  bool      `json:"public"` // listed on the page of the station
	Keep    bool      `json:"keep"`   // never deleted automatically
	Link    string    `json:"link"`   // whoever knows it can watch, also when it is not public
	Began   time.Time `json:"began"`
	Seconds float64   `json:"seconds"`
	Bytes   int64     `json:"bytes"`
	Width   int       `json:"width"`
	Height  int       `json:"height"`
	Codecs  string    `json:"codecs"`
	Head    int       `json:"head_bytes"` // size of the header in the file
	Count   int       `json:"segments"`
	Done    bool      `json:"done"`
}

type library struct {
	dir string

	mu   sync.Mutex
	list map[string][]*recording // of each station, the oldest first
}

var errRunning = errors.New("the recording is still running")

func openLibrary(dir string) *library {
	l := &library{dir: dir, list: map[string][]*recording{}}
	files, _ := filepath.Glob(filepath.Join(dir, "*", "*.json"))
	for _, f := range files {
		b, err := os.ReadFile(f)
		r := &recording{}
		if err == nil {
			err = json.Unmarshal(b, r)
		}
		if err == nil && (!recordingRE.MatchString(r.ID) || filepath.Base(filepath.Dir(f)) != r.Station || filepath.Base(f) != r.ID+".json") {
			err = errors.New("it belongs to another folder")
		}
		if err == nil && !r.Done { // the service was stopped in the middle
			err = l.repair(r)
		}
		if err != nil {
			slog.Error("recording not usable", "file", f, "err", err)
			continue
		}
		if r.Seconds < minRecording {
			l.erase(r)
			continue
		}
		l.list[r.Station] = append(l.list[r.Station], r)
	}
	for _, x := range l.list {
		slices.SortFunc(x, func(a, b *recording) int { return cmp.Or(a.Began.Compare(b.Began), strings.Compare(a.ID, b.ID)) })
	}
	return l
}

func (l *library) file(r *recording, ext string) string {
	return filepath.Join(l.dir, r.Station, r.ID+ext)
}

func (l *library) save(r *recording) error {
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return config.WriteFileAtomic(l.file(r, ".json"), b, 0o600)
}

func (l *library) erase(r *recording) error {
	var err error
	for _, ext := range []string{".json", ".idx", ".mp4", ".jpg"} { // without .json nobody looks for the others
		if e := os.Remove(l.file(r, ext)); e != nil && !errors.Is(e, os.ErrNotExist) {
			err = errors.Join(err, e)
		}
	}
	return err
}

// segmentAt is one entry of the index.
type segmentAt struct {
	offset int64
	size   int64
	dur    int64 // in units of av.Clock
	time   int64
}

func (s segmentAt) bytes() []byte {
	b := binary.BigEndian.AppendUint64(nil, uint64(s.offset))
	b = binary.BigEndian.AppendUint32(b, uint32(s.size))
	b = binary.BigEndian.AppendUint32(b, uint32(s.dur))
	return binary.BigEndian.AppendUint64(b, uint64(s.time))
}

func parseIndex(b []byte) []segmentAt {
	out := make([]segmentAt, 0, len(b)/indexSize)
	for ; len(b) >= indexSize; b = b[indexSize:] {
		out = append(out, segmentAt{int64(binary.BigEndian.Uint64(b)), int64(binary.BigEndian.Uint32(b[8:])), int64(binary.BigEndian.Uint32(b[12:])), int64(binary.BigEndian.Uint64(b[16:]))})
	}
	return out
}

// index reads the segments from number first on; n < 0 means all.
func (l *library) index(r *recording, first, n int) ([]segmentAt, error) {
	f, err := os.Open(l.file(r, ".idx"))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if n < 0 {
		b, err := io.ReadAll(f)
		return parseIndex(b), err
	}
	b := make([]byte, n*indexSize)
	if _, err := f.ReadAt(b, int64(first)*indexSize); err != nil {
		return nil, err
	}
	return parseIndex(b), nil
}

// finish completes the files of a recording from its index.
func (l *library) finish(r *recording) error {
	idx, err := l.index(r, 0, -1)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(l.file(r, ".mp4"), os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	for len(idx) > 0 && idx[len(idx)-1].offset+idx[len(idx)-1].size > fi.Size() {
		idx = idx[:len(idx)-1] // the picture did not reach the disk
	}
	end, dur := int64(r.Head), int64(0)
	points := make([]av.Point, len(idx))
	for i, s := range idx {
		end, dur = s.offset+s.size, dur+s.dur
		points[i] = av.Point{Time: s.time, Offset: s.offset}
	}
	head := make([]byte, r.Head)
	if _, err := f.ReadAt(head, 0); err != nil {
		return err
	}
	av.SetLength(head, dur)
	tail := av.Tail(points)
	if err := f.Truncate(end); err != nil {
		return err
	}
	if _, err := f.WriteAt(head, 0); err != nil {
		return err
	}
	if _, err := f.WriteAt(tail, end); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := os.Truncate(l.file(r, ".idx"), int64(len(idx))*indexSize); err != nil {
		return err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	r.Seconds, r.Bytes, r.Count, r.Done = float64(dur)/av.Clock, end+int64(len(tail)), len(idx), true
	return l.save(r)
}

func (l *library) repair(r *recording) error {
	if r.Head <= 0 || r.Head > 1<<20 {
		return errors.New("its description is damaged")
	}
	slog.Info("completing a recording that was interrupted", "station", r.Station, "recording", r.ID)
	return l.finish(r)
}

// of returns copies of the recordings of a station, the newest first.
func (l *library) of(station string) []recording {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := []recording{}
	for _, r := range slices.Backward(l.list[station]) {
		out = append(out, *r)
	}
	return out
}

func (l *library) get(station, id string) (recording, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.list[station] {
		if r.ID == id {
			return *r, true
		}
	}
	return recording{}, false
}

func (l *library) used(station string) (n int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.list[station] {
		n += r.Bytes
	}
	return n
}

// kept is the size of the recordings that are not deleted to make room.
func (l *library) kept(station string) (n int64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.list[station] {
		if r.Done && r.Keep {
			n += r.Bytes
		}
	}
	return n
}

// change sets what the station decides about a recording.
func (l *library) change(station, id string, f func(*recording)) (recording, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.list[station] {
		if r.ID == id {
			c := *r
			f(&c)
			if err := l.save(&c); err != nil {
				return c, err
			}
			r.Title, r.Public, r.Keep = c.Title, c.Public, c.Keep // the recorder reads the rest without the lock
			return c, nil
		}
	}
	return recording{}, os.ErrNotExist
}

func (l *library) remove(station, id string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.IndexFunc(l.list[station], func(r *recording) bool { return r.ID == id })
	if i < 0 {
		return os.ErrNotExist
	}
	r := l.list[station][i]
	if !r.Done {
		return errRunning
	}
	if err := l.erase(r); err != nil {
		return err
	}
	l.list[station] = slices.Delete(l.list[station], i, i+1)
	return nil
}

// makeRoom deletes the oldest recordings of a station until n bytes fit into
// its share. It reports false when what is left has to stay.
func (l *library) makeRoom(station string, n, share int64) bool {
	for l.used(station)+n > share {
		if !l.dropOldest(station) {
			return false
		}
	}
	return true
}

func (l *library) dropOldest(station string) bool {
	l.mu.Lock()
	id := ""
	for _, r := range l.list[station] {
		if r.Done && !r.Keep {
			id = r.ID
			break
		}
	}
	l.mu.Unlock()
	if id == "" || l.remove(station, id) != nil {
		return false
	}
	slog.Info("oldest recording deleted to make room", "station", station, "recording", id)
	return true
}

// purge deletes everything of a station that no longer exists.
func (l *library) purge(station string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, r := range l.list[station] {
		if !r.Done {
			return errRunning
		}
	}
	delete(l.list, station)
	return os.RemoveAll(filepath.Join(l.dir, station))
}

// clean deletes recordings after the time that their station has chosen, and
// those of stations that were deleted a week ago.
func (l *library) clean(stations map[string]*config.Video, now time.Time) {
	l.mu.Lock()
	var old []*recording
	for id, list := range l.list {
		if c := stations[id]; c != nil && c.KeepDays > 0 {
			for _, r := range list {
				if r.Done && !r.Keep && r.Began.Add(time.Duration(r.Seconds)*time.Second).AddDate(0, 0, c.KeepDays).Before(now) {
					old = append(old, r)
				}
			}
		}
	}
	l.mu.Unlock()
	for _, r := range old {
		if err := l.remove(r.Station, r.ID); err != nil {
			slog.Error("old recording not deleted", "station", r.Station, "recording", r.ID, "err", err)
			continue
		}
		slog.Info("old recording deleted", "station", r.Station, "recording", r.ID)
	}
	dirs, _ := os.ReadDir(l.dir)
	for _, d := range dirs {
		if !d.IsDir() || !config.ValidStationID(d.Name()) {
			continue
		}
		dir := filepath.Join(l.dir, d.Name())
		mark := filepath.Join(dir, lostMarker)
		if stations[d.Name()] != nil {
			os.Remove(mark)
			continue
		}
		fi, err := os.Stat(mark)
		if err != nil {
			os.WriteFile(mark, nil, 0o600)
			continue
		}
		if now.Sub(fi.ModTime()) > lostAfter {
			err := l.purge(d.Name())
			slog.Info("recordings of a deleted station removed", "station", d.Name(), "err", err)
		}
	}
}

// playlist lists a finished recording. Neighbouring segments are joined, so
// that a long one does not have thousands of them.
func (l *library) playlist(r *recording) (string, error) {
	idx, err := l.index(r, 0, -1)
	if err != nil {
		return "", err
	}
	const want = 6 * av.Clock
	var b strings.Builder
	target, n := int64(1), 0
	var list strings.Builder
	for i := 0; i < len(idx); i += n {
		dur := int64(0)
		for n = 0; i+n < len(idx) && n < maxJoined && (n == 0 || dur+idx[i+n].dur <= want+av.Clock/2); n++ {
			dur += idx[i+n].dur
		}
		target = max(target, (dur+av.Clock/2)/av.Clock)
		fmt.Fprintf(&list, "#EXTINF:%.5f,\n%d-%d.m4s\n", float64(dur)/av.Clock, i, n)
	}
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n#EXT-X-MEDIA-SEQUENCE:0\n#EXT-X-PLAYLIST-TYPE:VOD\n#EXT-X-INDEPENDENT-SEGMENTS\n#EXT-X-MAP:URI=\"init.mp4\"\n", target)
	b.WriteString(list.String())
	b.WriteString("#EXT-X-ENDLIST\n")
	return b.String(), nil
}

// open returns the file with segments n to n+count-1, and where they are.
func (l *library) open(r *recording, first, count int) (f *os.File, offset, size int64, err error) {
	if first < 0 || count < 1 || count > maxJoined || first+count > r.Count {
		return nil, 0, 0, os.ErrNotExist
	}
	idx, err := l.index(r, first, count)
	if err != nil {
		return nil, 0, 0, err
	}
	last := idx[len(idx)-1]
	f, err = os.Open(l.file(r, ".mp4"))
	return f, idx[0].offset, last.offset + last.size - idx[0].offset, err
}

const maxJoined = 8
