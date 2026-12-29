package video

import (
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/transcode"
)

// The ladder of a station are the smaller qualities that viewers with a slow
// line get. The transcoder makes them. When it fails, only they are missing.

const (
	ladderQueue = 900             // packets; about ten seconds
	ladderAhead = int64(av.Clock) // sound before the first picture must not have a time below zero
	mainQuality = "main"
)

// quality is one smaller version.
type quality struct {
	height int
	live   *av.Live
}

func (q *quality) name() string { return strconv.Itoa(q.height) }

type ladder struct {
	st *station

	mu      sync.Mutex
	list    []*quality // the best first
	problem string
	made    int           // kbps of all of them, for the panel
	before  chan struct{} // closed when the last job is over
	waiting atomic.Bool   // a job waits for the one before

	// Only for the writer of the stream.
	run   *ladderRun
	retry time.Time
	last  int64
}

// ladderRun is one connection to the transcoder.
type ladderRun struct {
	in      chan *av.Packet
	list    []*quality
	heights []int
	video   *av.Video
	audio   *av.Audio
	offset  int64 // time of the source that is zero for the transcoder
	once    sync.Once
	failed  chan struct{}
	done    chan struct{}
}

// wanted are the heights that make sense for a picture.
func wanted(chosen []int, v *av.Video) []int {
	out := []int{}
	for _, h := range transcode.Heights {
		if slices.Contains(chosen, h) && h < v.Height {
			out = append(out, h)
		}
	}
	return out
}

// feed gets every packet of the stream after it is in the main quality.
func (l *ladder) feed(p *av.Packet, v *av.Video, a *av.Audio, now time.Time) {
	r := l.run
	if r == nil && !(p.Video && p.Key) {
		return
	}
	if p.Video && p.Key && v != nil {
		heights := wanted(l.st.cfg.Load().Video.Qualities, v)
		if r != nil && (!v.Same(r.video) || !a.Same(r.audio) || !slices.Equal(heights, r.heights) || p.DTS < l.last || p.DTS > l.last+10*av.Clock) {
			l.stop()
			r = nil
		}
		if r == nil && len(heights) > 0 && now.After(l.retry) && !l.waiting.Load() {
			r = l.start(p, v, a, heights)
		}
		if r == nil && len(heights) == 0 {
			l.reset() // or viewers would stay at a quality that stands still
		}
	}
	if p.Video {
		l.last = p.DTS
	}
	if r == nil {
		return
	}
	select {
	case <-r.failed:
		l.stop()
		l.retry = now.Add(l.st.s.cfg.Retry)
		return
	default:
	}
	select {
	case r.in <- p:
	default:
		l.report("slow", 0)
		slog.Warn("the transcoder does not keep up", "station", l.st.id)
		r.fail()
		l.stop()
		l.retry = now.Add(2 * l.st.s.cfg.Retry)
	}
}

func (r *ladderRun) fail() { r.once.Do(func() { close(r.failed) }) }

func (l *ladder) report(problem string, kbps int) {
	l.mu.Lock()
	l.problem, l.made = problem, kbps
	l.mu.Unlock()
}

func (l *ladder) failed() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.problem != ""
}

// stop ends the running job; what is on its way still arrives.
func (l *ladder) stop() {
	if l.run != nil {
		close(l.run.in)
		l.run = nil
	}
}

// reset forgets all qualities, because the broadcast is over or none are wanted.
func (l *ladder) reset() {
	l.mu.Lock()
	list := l.list
	l.list, l.problem, l.made = nil, "", 0
	l.mu.Unlock()
	for _, q := range list {
		q.live.Forget()
	}
}

func (l *ladder) start(p *av.Packet, v *av.Video, a *av.Audio, heights []int) *ladderRun {
	r := &ladderRun{in: make(chan *av.Packet, ladderQueue), heights: heights, video: v, audio: a, offset: p.DTS - ladderAhead, failed: make(chan struct{}), done: make(chan struct{})}
	l.mu.Lock()
	for _, h := range heights {
		i := slices.IndexFunc(l.list, func(q *quality) bool { return q.height == h })
		if i < 0 {
			live := av.NewLive()
			live.Main = l.st.live
			r.list = append(r.list, &quality{h, live})
		} else {
			r.list = append(r.list, l.list[i])
		}
	}
	l.list = r.list
	before := l.before
	l.before = r.done
	l.mu.Unlock()
	l.run = r
	l.waiting.Store(true)
	l.st.s.work.Go(func() { l.work(r, before) })
	return r
}

// work passes the stream on to the transcoder and its answers to the qualities.
func (l *ladder) work(r *ladderRun, before chan struct{}) {
	defer close(r.done)
	if before != nil {
		<-before // the writers of a quality must not meet
	}
	l.waiting.Store(false)
	q := transcode.Request{Name: l.st.id}
	total := 0
	for _, h := range r.heights {
		k := transcode.Kbps(h, r.video.FPS)
		q.Outputs = append(q.Outputs, transcode.Output{Height: h, Kbps: k})
		total += k
	}
	fail := func(err error) {
		slog.Warn("no smaller qualities", "station", l.st.id, "err", err)
		l.mu.Lock()
		if l.made = 0; l.problem != "slow" {
			l.problem = "failed"
		}
		l.mu.Unlock()
		r.fail()
		for _, x := range r.list {
			x.live.Forget()
		}
		for range r.in { // until the writer has noticed
		}
	}
	c, err := transcode.Dial(filepath.Join(l.st.s.cfg.TranscodeDir, transcode.Socket), q)
	if err != nil {
		fail(err)
		return
	}
	defer c.Close()
	l.report("", total)
	go func() { // a stream that is given up must not wait for a transcoder that hangs
		select {
		case <-r.failed:
			c.Close()
		case <-r.done:
		}
	}()
	sent := make(chan struct{})
	go func() {
		defer close(sent)
		b := av.FLVHead(true, r.audio != nil)
		b = av.AppendTag(b, true, 0, av.VideoHeader(r.video))
		if r.audio != nil {
			b = av.AppendTag(b, false, 0, av.AudioHeader(r.audio))
		}
		var err error
		for p := range r.in {
			if at := (p.DTS - r.offset) * 1000 / av.Clock; at >= 0 && err == nil {
				b = av.AppendTag(b, p.Video, uint32(at), av.Body(p))
				c.SetWriteDeadline(time.Now().Add(20 * time.Second))
				if _, err = c.Write(b); err != nil {
					r.fail()
				}
				b = b[:0]
			}
		}
		if err == nil {
			c.CloseWrite()
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
		}
	}()

	// Every output is an FLV stream of its own.
	var readers sync.WaitGroup
	pipes := make([]*io.PipeWriter, len(r.list))
	for i, x := range r.list {
		rd, w := io.Pipe()
		pipes[i] = w
		readers.Go(func() {
			err := x.read(rd, r)
			rd.CloseWithError(errors.Join(err, io.ErrClosedPipe))
			x.live.Break()
		})
	}
	block := make([]byte, 64<<10)
	for {
		i, data, rerr := c.Next(block)
		if rerr != nil {
			err = rerr
			break
		}
		if i >= len(pipes) {
			err = av.ErrFormat
			break
		}
		if _, err = pipes[i].Write(data); err != nil {
			break
		}
	}
	for _, w := range pipes {
		w.Close()
	}
	readers.Wait()
	regular := false
	select {
	case <-sent:
		select {
		case <-r.failed: // sending has noticed it first
		default:
			regular = true
		}
	default:
	}
	c.Close()
	if !regular {
		fail(err)
	}
	<-sent
}

// read puts the output of the transcoder into the segments of a quality.
func (x *quality) read(rd io.Reader, r *ladderRun) error {
	if err := av.ReadFLVHead(rd); err != nil {
		return err
	}
	var tags av.Tags
	for {
		kind, ms, body, err := av.ReadTag(rd, 16<<20)
		if err != nil {
			return err
		}
		if kind != 8 && kind != 9 {
			continue
		}
		p, err := tags.Tag(kind == 9, ms, body)
		if err != nil {
			return err
		}
		if p == nil || tags.Video == nil {
			continue
		}
		p.DTS, p.PTS = p.DTS+r.offset, p.PTS+r.offset
		if err := x.live.Write(p, tags.Video, tags.Audio, time.Now()); err != nil {
			return err
		}
	}
}

// ready returns the qualities that are as far as the main stream.
func (l *ladder) ready() []*quality {
	l.mu.Lock()
	list := slices.Clone(l.list)
	l.mu.Unlock()
	return slices.DeleteFunc(list, func(q *quality) bool { return !q.live.Beside(l.st.live) })
}

func (l *ladder) find(name string) *quality {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, q := range l.list {
		if q.name() == name {
			return q
		}
	}
	return nil
}
