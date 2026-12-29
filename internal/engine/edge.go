package engine

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/cluster"
	"rootstation.com/broadcast-server/internal/stream"
)

// An edge fetches a stream from the main server when the first listener asks
// for it, and stops some time after the last one has left.
const (
	pullIdle    = time.Minute
	pullWait    = 8 * time.Second // how long a listener waits for the first audio
	pullSilence = 3 * relayPing
	offlineFor  = 2 * time.Second // do not ask again earlier
)

type puller struct {
	mu      sync.Mutex
	ready   chan struct{} // not nil while a pull runs; closed when audio is there or will not come
	offline time.Time
	touched atomic.Int64
}

// originClient changes only with the settings of the main server.
type originClient struct {
	peer cluster.Peer
	http *http.Client
}

func (e *Engine) setOrigin(p *cluster.Peer) {
	old := e.origin.Load()
	switch {
	case p == nil:
		e.origin.Store(nil)
	case old == nil || old.peer != *p:
		e.origin.Store(&originClient{*p, p.Client(0)})
	}
}

// wake makes sure that an edge has the stream, if the main server has it.
func (e *Engine) wake(ctx context.Context, m *mount) {
	if !e.cfg.Edge {
		return
	}
	m.pull.touched.Store(time.Now().UnixNano())
	p := m.Program()
	playing := p != nil && p.Ring.Head() > 0
	m.pull.mu.Lock()
	if m.pull.ready == nil {
		if time.Now().Before(m.pull.offline) || e.closing.Load() {
			m.pull.mu.Unlock()
			return
		}
		m.pull.ready = make(chan struct{})
		go e.pullMount(m, m.pull.ready)
	}
	ready := m.pull.ready
	m.pull.mu.Unlock()
	if playing {
		return
	}
	t := time.NewTimer(pullWait)
	defer t.Stop()
	select {
	case <-ready:
	case <-t.C:
	case <-ctx.Done():
	}
}

var (
	errOffline = errors.New("offline")
	errEnded   = errors.New("ended")
	errUnused  = errors.New("no listeners")

	errNewFormat = errors.New("the format has changed")
)

func (e *Engine) pullMount(m *mount, ready chan struct{}) {
	var once sync.Once
	signal := func() { once.Do(func() { close(ready) }) }
	src := &stream.Source{ID: "relay", Started: time.Now(), Kick: func() {}}
	st := &pullState{}
	pause := 200 * time.Millisecond
	log := slog.With("mount", m.path())
	log.Info("relay started")
loop:
	for {
		start := time.Now()
		err := e.pullOnce(m, src, st, signal)
		m.Detach(src) // listeners keep their connection for a while
		switch {
		case errors.Is(err, errNewFormat):
			continue
		case errors.Is(err, errEnded), errors.Is(err, errUnused), m.Program() == nil, m.removed.Load():
			log.Info("relay ended", "reason", err)
			break loop
		}
		// A main server that has just started does not have the stream yet. The
		// listeners wait as long as they would for a lost source.
		if !errors.Is(err, errOffline) {
			log.Warn("relay interrupted, trying again", "err", err)
		}
		if time.Since(start) > 10*time.Second {
			pause = 200 * time.Millisecond
		}
		select {
		case <-e.stop:
			break loop
		case <-time.After(pause):
		}
		pause = min(2*pause, 2*time.Second)
	}
	m.pull.mu.Lock()
	m.pull.ready = nil
	m.pull.offline = time.Now().Add(offlineFor)
	m.pull.mu.Unlock()
	signal()
}

// pullState lets a new connection continue where the last one broke off.
type pullState struct {
	program string
	next    uint64
	head    *audio.Head
}

func (e *Engine) pullOnce(m *mount, src *stream.Source, st *pullState, signal func()) error {
	o := e.origin.Load()
	if o == nil {
		return errOffline
	}
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	u := "https://origin/v1/relay/" + url.PathEscape(m.station.id) + "/" + url.PathEscape(m.name)
	if m.Program() != nil && st.program != "" {
		u += "?program=" + url.QueryEscape(st.program) + "&from=" + strconv.FormatUint(st.next, 10)
	}
	req, err := http.NewRequestWithContext(ctx, "GET", u, nil)
	if err != nil {
		return err
	}
	watchdog := time.AfterFunc(pullSilence, func() { cancel(errors.New("the main server is silent")) })
	defer watchdog.Stop()
	done := make(chan struct{})
	defer close(done)
	go func() { // ends the relay when nobody listens
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-e.stop:
				cancel(errUnused)
				return
			case <-t.C:
				if m.removed.Load() || m.listenerCount() == 0 && time.Since(time.Unix(0, m.pull.touched.Load())) > pullIdle {
					cancel(errUnused)
					return
				}
			}
		}
	}()
	fail := func(err error) error {
		if c := context.Cause(ctx); c != nil {
			err = c
		}
		if errors.Is(err, errUnused) {
			m.End(src, "unused")
		}
		return err
	}
	r, err := o.http.Do(req)
	if err != nil {
		return fail(err)
	}
	defer r.Body.Close()
	if r.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 200))
		if r.StatusCode == http.StatusNotFound {
			return errOffline
		}
		return fmt.Errorf("the main server answered %s: %s", r.Status, bytes.TrimSpace(b))
	}
	rd := bufio.NewReaderSize(r.Body, 64<<10)
	var hello relayHello
	var segs []*stream.Segment
	attached, first := false, false
	attach := func() error {
		if attached {
			return nil
		}
		attached = true
		m.hls.Restore(hello.Discontinuity, segs)
		m.mu.Lock()
		m.info = hello.Info
		m.mu.Unlock()
		src.ContentType = hello.ContentType
		return m.Attach(src)
	}
	for {
		typ, j, data, err := readFrame(rd)
		if err != nil {
			return fail(err)
		}
		watchdog.Reset(pullSilence)
		m.bytesIn.Add(int64(len(j) + len(data)))
		if hello.Program == "" && typ != frameHello {
			return errors.New("relay protocol error")
		}
		switch typ {
		case frameHello:
			if err := json.Unmarshal(j, &hello); err != nil || hello.Program == "" || hello.Format.SampleRate <= 0 {
				return errors.New("relay protocol error")
			}
			if hello.Format.Codec.HLS() {
				st.head = nil
			}
			first = st.program != "" && st.program != hello.Program // the main server has started again
			st.program = hello.Program
			if hello.Segments == 0 {
				if err := attach(); err != nil {
					return err
				}
			}
		case frameSegment:
			var i stream.SegmentInfo
			if err := json.Unmarshal(j, &i); err != nil {
				return err
			}
			if attached {
				m.hls.Append(stream.NewSegment(i, data))
			} else if segs = append(segs, stream.NewSegment(i, data)); len(segs) == hello.Segments {
				if err := attach(); err != nil {
					return err
				}
			}
		case frameRendition:
			var i relayRendition
			if err := json.Unmarshal(j, &i); err != nil {
				return err
			}
			if x := m.rendition(i.Kbps); x != nil {
				x.r.Put(stream.NewSegment(i.SegmentInfo, data))
			}
		case frameHead:
			// The same headers after a lost connection do not begin a new stream.
			if st.head == nil || !bytes.Equal(st.head.Data, data) {
				st.head = &audio.Head{Data: data}
			}
		case frameChunk:
			var c relayChunk
			if err := json.Unmarshal(j, &c); err != nil {
				return err
			}
			if !attached {
				return errors.New("relay protocol error")
			}
			if c.Title != nil {
				m.SetTitle(stream.NewTitle(c.Title.Text, c.Title.URL))
			}
			if !m.Push(src, &stream.Chunk{Data: data, Dur: c.Dur, Format: hello.Format, Head: st.head, Disc: c.Disc || first, HLS: c.HLS}) {
				return errors.New("replaced")
			}
			first, st.next = false, c.N+1
			signal()
		case frameEnd:
			var x relayEnd
			json.Unmarshal(j, &x)
			m.End(src, cmpOr(x.Reason, stream.EndSourceLost))
			if x.Reason == stream.EndFormatChange {
				st.program = "" // the next program follows at once
				return errNewFormat
			}
			return errEnded
		}
	}
}

// edgeReport is sent to the main server every second.
type edgeReport struct {
	Started   time.Time   `json:"started"`
	Version   string      `json:"version"`
	Stopping  bool        `json:"stopping,omitempty"`
	Listeners int64       `json:"listeners"`
	Mounts    []edgeMount `json:"mounts"`

	Video     bool  `json:"video,omitempty"` // it can pass on video
	Viewers   int64 `json:"viewers,omitempty"`
	VideoMbps int64 `json:"video_mbps,omitempty"`
}

type edgeMount struct {
	Station string `json:"s"`
	Mount   string `json:"m"`
	Now     int    `json:"n"`
	HLS     int    `json:"h"`
	Joined  int64  `json:"j"`
	Left    int64  `json:"l"`
}

const (
	reportEvery = time.Second
	reportValid = 4 * time.Second // then listeners are sent elsewhere
)

func (e *Engine) report(ctx context.Context) error {
	o := e.origin.Load()
	if o == nil {
		return nil
	}
	r := edgeReport{Started: e.started, Stopping: e.closing.Load(), Version: Version, Listeners: e.metrics.listeners.Load(),
		Video: true, Viewers: e.video.edge.count(), VideoMbps: e.video.flow.mbps.Load()}
	for _, m := range *e.order.Load() {
		m.mu.Lock()
		if m.joined > 0 {
			r.Mounts = append(r.Mounts, edgeMount{m.station.id, m.name, len(m.listeners) + m.hlsListeners, m.hlsListeners, m.joined, m.left})
		}
		m.mu.Unlock()
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "POST", "https://origin/v1/edge/report", bytes.NewReader(b))
	if err != nil {
		return err
	}
	res, err := o.http.Do(req)
	if err != nil {
		return err
	}
	var ans edgeAnswer
	err = json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&ans)
	res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return errors.New("the main server answered " + res.Status)
	}
	if err != nil {
		return err
	}
	e.setElsewhere(ans)
	return nil
}

func (e *Engine) reportLoop() {
	t := time.NewTicker(reportEvery)
	defer t.Stop()
	last := time.Now()
	for {
		err := e.report(context.Background())
		if err == nil {
			last = time.Now()
		} else if time.Since(last) > reportValid {
			e.setElsewhere(edgeAnswer{}) // unknown, so only the own listeners count
		}
		msg := ""
		if err != nil {
			msg = err.Error()
		}
		if old := e.originErr.Swap(&msg); err != nil && (old == nil || *old == "") {
			slog.Warn("main server not reachable", "err", err)
		} else if err == nil && old != nil && *old != "" {
			slog.Info("main server reachable again")
		}
		select {
		case <-e.stop:
			return
		case <-t.C:
		}
	}
}
