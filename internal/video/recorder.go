package video

import (
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/av"
)

const (
	minRecording = 10.0 // seconds; shorter ones are not kept
	maxRecording = 12 * 3600 * int64(av.Clock)
	recordQueue  = 32 // segments that may wait for a slow disk
)

// recorder writes the stream of one station to the disk. It has its own
// goroutine, so that a slow disk does not hold up the viewers.
type recorder struct {
	st    *station
	queue chan *av.Segment // nil: the broadcast is over
	stop  chan struct{}
	done  chan struct{}
	once  sync.Once
	lost  atomic.Bool // a segment is missing

	// Only for the goroutine.
	cur    *recording
	head   *av.Head
	mp4    *os.File
	idx    *os.File
	offset int64
	start  int64 // time in the stream that is zero in the file
	time   int64
	failed time.Time // the last time that recording was not possible
}

func newRecorder(st *station) *recorder {
	r := &recorder{st: st, queue: make(chan *av.Segment, recordQueue), stop: make(chan struct{}), done: make(chan struct{})}
	go r.run()
	return r
}

// add takes a complete segment, or nil at the end of a broadcast.
func (r *recorder) add(s *av.Segment) {
	select {
	case r.queue <- s:
	case <-r.stop:
	default: // a gap would be worse than a second file
		r.lost.Store(true)
		slog.Error("recording: the disk is too slow, a segment is lost", "station", r.st.id)
		r.st.recordProblem("record_slow")
	}
}

// close completes the recording and waits for it.
func (r *recorder) close() {
	r.once.Do(func() { close(r.stop) })
	<-r.done
}

func (r *recorder) run() {
	defer close(r.done)
	for {
		select {
		case s := <-r.queue:
			r.take(s)
		case <-r.stop:
			for {
				select {
				case s := <-r.queue:
					r.take(s)
					continue
				default:
				}
				r.end()
				return
			}
		}
	}
}

func (r *recorder) take(s *av.Segment) {
	c := r.st.cfg.Load().Video
	if s == nil || !c.Record {
		r.end()
		return
	}
	if s.Filler { // left out, as if it had not been there
		r.start += s.Dur
		return
	}
	share := int64(c.RecordGB) * 1e9
	// Half of what is not taken by recordings that are kept is the most for one
	// file. The oldest file is deleted when the share is used up, and that must
	// not be the one before of the same broadcast right after it has ended.
	free := share - r.st.s.library.kept(r.st.id)
	if r.lost.Swap(false) || r.cur != nil && (!s.Head.Same(r.head) || r.time > maxRecording || r.offset > free/2) {
		r.end()
	}
	code, err := r.write(s, share)
	if err != nil {
		slog.Error("recording stopped", "station", r.st.id, "err", err)
		r.end()
	}
	if code != "" && time.Since(r.failed) > time.Minute {
		r.failed = time.Now()
		r.st.recordProblem(code)
	}
}

// write returns a code for the panel when recording is not possible.
func (r *recorder) write(s *av.Segment, share int64) (code string, err error) {
	lib := r.st.s.library
	if share-lib.kept(r.st.id) < share/20 || !lib.makeRoom(r.st.id, int64(s.Size), share) {
		if r.cur != nil {
			r.end()
		}
		return "record_full", nil
	}
	if free := diskFree(lib.dir); free >= 0 && free < reserve {
		if r.cur != nil {
			r.end()
		}
		return "disk_full", nil
	}
	if r.cur == nil {
		if err := r.begin(s); err != nil {
			return "record_failed", err
		}
	}
	at := segmentAt{offset: r.offset, dur: s.Dur, time: r.time}
	for i, p := range s.Parts {
		data, first := p.Moved(r.start, s.Head.Audio)
		if i == 0 {
			at.time = first
		}
		n, err := r.mp4.Write(data)
		r.offset += int64(n)
		if err != nil {
			return "record_failed", err
		}
	}
	at.size = r.offset - at.offset
	if _, err := r.idx.Write(at.bytes()); err != nil {
		return "record_failed", err
	}
	r.time += s.Dur
	lib.mu.Lock()
	r.cur.Seconds, r.cur.Bytes, r.cur.Count = float64(r.time)/av.Clock, r.offset, r.cur.Count+1
	lib.mu.Unlock()
	return "", nil
}

func (r *recorder) begin(s *av.Segment) error {
	lib := r.st.s.library
	v := s.Head.Video
	head := av.RecordHeader(v, s.Head.Audio)
	x := &recording{ID: fmt.Sprintf("%s-%08x", s.Began.UTC().Format("20060102-150405"), rand.Uint32()), Station: r.st.id, Public: r.st.cfg.Load().Video.Publish, Link: newID()[:16], Began: s.Began.UTC().Truncate(time.Second),
		Width: v.Width, Height: v.Height, Codecs: s.Head.Codecs(), Head: len(head)}
	if err := os.MkdirAll(lib.dir+"/"+r.st.id, 0o750); err != nil {
		return err
	}
	var err error
	if r.mp4, err = os.OpenFile(lib.file(x, ".mp4"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err != nil {
		return err
	}
	if r.idx, err = os.OpenFile(lib.file(x, ".idx"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600); err == nil {
		if _, err = r.mp4.Write(head); err == nil {
			err = lib.save(x)
		}
	}
	if err != nil {
		r.mp4.Close()
		if r.idx != nil {
			r.idx.Close()
		}
		return errors.Join(err, lib.erase(x))
	}
	r.cur, r.head, r.offset, r.time = x, s.Head, int64(len(head)), 0
	r.start = s.Parts[0].Start(s.Head.Audio)
	lib.mu.Lock()
	lib.list[x.Station] = append(lib.list[x.Station], x)
	lib.mu.Unlock()
	r.st.recording.Store(true)
	r.st.recordProblem("")
	slog.Info("recording started", "station", r.st.id, "recording", x.ID)
	return nil
}

func (r *recorder) end() {
	x := r.cur
	if x == nil {
		return
	}
	r.cur, r.head = nil, nil
	r.st.recording.Store(false)
	r.mp4.Close()
	r.idx.Close()
	lib := r.st.s.library
	if err := lib.finish(x); err != nil {
		slog.Error("recording not completed", "station", r.st.id, "recording", x.ID, "err", err)
		r.st.recordProblem("record_failed")
		return // the next start tries again
	}
	all, _ := lib.get(x.Station, x.ID)
	slog.Info("recording complete", "station", r.st.id, "recording", x.ID, "seconds", int(all.Seconds), "bytes", all.Bytes)
	if all.Seconds < minRecording {
		lib.remove(x.Station, x.ID)
		return
	}
	go r.st.s.recordingPoster(all)
}
