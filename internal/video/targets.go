package video

import (
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/restream"
)

// Targets are other platforms that get the stream at the same time. The
// forwarder connects to them. A target that is slow or refuses loses only its
// own copy.

const (
	targetQueue = 900 // packets; about ten seconds
	firstRetry  = 5 * time.Second
	lastRetry   = time.Minute
)

// States of a target.
const (
	targetWaiting    = "waiting" // for the next try, or for a key frame
	targetConnecting = "connecting"
	targetConnected  = "connected"
)

type targetStatus struct {
	ID      string    `json:"id"`
	State   string    `json:"state"`
	Since   time.Time `json:"since"`
	Problem string    `json:"problem,omitempty"` // why the last try failed: address, refused, unreachable, lost, slow, service
	Detail  string    `json:"detail,omitempty"`  // what the platform said
}

type targets struct {
	st *station

	mu   sync.Mutex
	list []*target
	cfg  *config.Station // that list belongs to
}

type target struct {
	config.VideoTarget
	name string // for the log
	in   chan targetItem
	skip bool // the queue was full: go on with the next key frame

	mu     sync.Mutex
	status targetStatus
}

type targetItem struct {
	p *av.Packet
	v *av.Video
	a *av.Audio
}

func (t *target) set(state, problem, detail string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.status.State != state {
		t.status.State, t.status.Since = state, time.Now().UTC().Truncate(time.Second)
	}
	if problem != "" || state == targetConnected {
		t.status.Problem, t.status.Detail = problem, detail
	}
}

// feed gets every packet of the stream.
func (o *targets) feed(p *av.Packet, v *av.Video, a *av.Audio) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if c := o.st.cfg.Load(); c != o.cfg {
		o.cfg = c
		o.update(c.Video.Targets)
	}
	for _, t := range o.list {
		if t.skip && !(p.Video && p.Key) {
			continue
		}
		t.skip = false
		select {
		case t.in <- targetItem{p, v, a}:
		default:
			t.skip = true
		}
	}
}

// update is called with o.mu held.
func (o *targets) update(want []config.VideoTarget) {
	var list []*target
	for _, t := range o.list {
		if slices.Contains(want, t.VideoTarget) {
			list = append(list, t)
		} else {
			close(t.in)
		}
	}
	for _, w := range want {
		if slices.ContainsFunc(list, func(t *target) bool { return t.VideoTarget == w }) {
			continue
		}
		t := &target{VideoTarget: w, name: o.st.id + "/" + w.ID, in: make(chan targetItem, targetQueue)}
		t.status = targetStatus{ID: w.ID, State: targetWaiting, Since: time.Now().UTC().Truncate(time.Second)}
		list = append(list, t)
		o.st.s.work.Go(func() { t.work(filepath.Join(o.st.s.cfg.ForwardDir, restream.Socket)) })
	}
	o.list = list
}

// reset ends all of them, because the broadcast is over.
func (o *targets) reset() {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.update(nil)
	o.cfg = nil
}

func (o *targets) states() []targetStatus {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []targetStatus
	for _, t := range o.list {
		t.mu.Lock()
		out = append(out, t.status)
		t.mu.Unlock()
	}
	return out
}

// targetRun is one connection to the forwarder.
type targetRun struct {
	c     *restream.Conn
	v     *av.Video
	a     *av.Audio
	began time.Time
	at    int64 // time of the last picture, in ticks since the beginning
	shift int64
	wall  time.Time
	gone  chan string // why it ended
	b     []byte
}

func (t *target) work(socket string) {
	var r *targetRun
	var retry time.Time
	pause := firstRetry
	stop := func(problem string) {
		r.c.Close()
		if told := <-r.gone; told != "" { // already noted, with details
			problem = told
		} else {
			t.set(targetWaiting, problem, "")
		}
		if time.Since(r.began) > 2*time.Minute {
			pause = firstRetry
		}
		if problem == "address" || problem == "refused" { // somebody has to change something
			pause = lastRetry
		}
		retry = time.Now().Add(pause)
		pause = min(2*pause, lastRetry)
		r = nil
	}
	for x := range t.in {
		if r != nil {
			select {
			case why := <-r.gone:
				r.gone <- why
				stop("lost")
			default:
			}
		}
		if r == nil {
			if !x.p.Video || !x.p.Key || time.Now().Before(retry) {
				continue
			}
			t.set(targetConnecting, "", "")
			c, err := restream.Dial(socket, restream.Request{Name: t.name, URL: t.URL, Key: t.Key, Width: x.v.Width, Height: x.v.Height, FPS: x.v.FPS})
			if err != nil {
				slog.Warn("the forwarder is not reachable", "target", t.name, "err", err)
				t.set(targetWaiting, "service", "")
				retry = time.Now().Add(lastRetry / 2)
				continue
			}
			r = &targetRun{c: c, began: time.Now(), wall: time.Now(), shift: -x.p.DTS, gone: make(chan string, 1), b: av.FLVHead(true, x.a != nil)}
			go t.listen(r)
		}
		if err := r.write(x); err != nil {
			stop("slow")
		}
	}
	if r != nil {
		r.c.Close()
	}
}

// listen notes what the forwarder says.
func (t *target) listen(r *targetRun) {
	why := ""
	for {
		a, err := r.c.Next()
		if err != nil {
			break
		}
		if a.Code == "connected" {
			t.set(targetConnected, "", "")
			continue
		}
		why = a.Code
		t.set(targetWaiting, a.Code, strings.ToValidUTF8(a.Error, ""))
	}
	r.gone <- why
}

func (r *targetRun) write(x targetItem) error {
	now := time.Now()
	at := x.p.DTS + r.shift
	if d := at - r.at; d < -av.Clock || d > 2*av.Clock { // another encoder, or the backup video
		r.shift += r.at + int64(now.Sub(r.wall)*av.Clock/time.Second) - at
		at = x.p.DTS + r.shift
	}
	at = max(at, 0)
	ms := uint32(at * 1000 / av.Clock)
	if x.p.Video {
		r.at, r.wall = at, now
	}
	if !x.v.Same(r.v) {
		r.v = x.v
		r.b = av.AppendTag(r.b, true, ms, av.VideoHeader(x.v))
	}
	if x.a != nil && !x.a.Same(r.a) {
		r.a = x.a
		r.b = av.AppendTag(r.b, false, ms, av.AudioHeader(x.a))
	}
	r.b = av.AppendTag(r.b, x.p.Video, ms, av.Body(x.p))
	r.c.SetWriteDeadline(now.Add(20 * time.Second))
	_, err := r.c.Write(r.b)
	r.b = r.b[:0]
	return err
}
