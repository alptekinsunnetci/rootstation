package engine

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/stream"
)

// The relay protocol carries one mount from the main server to an edge. It is
// a sequence of frames: type, length of the JSON part, length of the data
// part, JSON, data. Chunks keep their HLS place, so all servers offer the same
// segments.
const (
	frameHello     = 'H' // relayHello, always first
	frameSegment   = 'S' // stream.SegmentInfo + segment, history for HLS; later ones where chunks do not fit HLS
	frameHead      = 'O' // no JSON + headers of the stream that the next chunks belong to
	frameRendition = 'R' // relayRendition + segment of an extra quality
	frameChunk     = 'C' // relayChunk + audio
	framePing      = 'P'
	frameEnd       = 'E' // relayEnd, the program is over

	maxFrameJSON = 64 << 10
	maxFrameData = 4 << 20
	relayPing    = 5 * time.Second
)

type relayHello struct {
	Program       string       `json:"program"`
	Format        audio.Format `json:"format"`
	ContentType   string       `json:"content_type"`
	Discontinuity uint64       `json:"discontinuity"`
	Segments      int          `json:"segments"` // frames of history that follow
	Info          sourceInfo   `json:"info"`
}

type relayChunk struct {
	N     uint64        `json:"n"`
	Dur   time.Duration `json:"d"`
	Disc  bool          `json:"x,omitempty"`
	HLS   stream.SegPos `json:"h"`
	Title *relayTitle   `json:"t,omitempty"` // only when it changed
}

type relayTitle struct {
	Text string `json:"text"`
	URL  string `json:"url,omitempty"`
}

type relayRendition struct {
	Kbps int `json:"kbps"`
	stream.SegmentInfo
}

type relayEnd struct {
	Reason string `json:"reason"`
}

func appendFrame(b []byte, typ byte, v any, data []byte) []byte {
	j, _ := json.Marshal(v)
	b = append(b, typ)
	b = binary.BigEndian.AppendUint32(b, uint32(len(j)))
	b = binary.BigEndian.AppendUint32(b, uint32(len(data)))
	return append(append(b, j...), data...)
}

func readFrame(r io.Reader) (typ byte, j, data []byte, err error) {
	var head [9]byte
	if _, err = io.ReadFull(r, head[:]); err != nil {
		return
	}
	n, d := binary.BigEndian.Uint32(head[1:]), binary.BigEndian.Uint32(head[5:])
	if n > maxFrameJSON || d > maxFrameData {
		return 0, nil, nil, errors.New("relay frame too large")
	}
	b := make([]byte, n+d)
	_, err = io.ReadFull(r, b)
	return head[0], b[:n], b[n:], err
}

// serveRelay sends a mount to an edge until the program or the edge ends.
// Like any listener, a slow edge skips audio and holds nobody up.
func (e *Engine) serveRelay(w http.ResponseWriter, r *http.Request, allowed func() bool) {
	m := e.lookup("/" + r.PathValue("station") + "/" + r.PathValue("mount"))
	if m == nil {
		http.Error(w, "no such mount", http.StatusNotFound)
		return
	}
	from, _ := strconv.ParseUint(r.URL.Query().Get("from"), 10, 64)
	start, ok := m.Relay(r.URL.Query().Get("program"), from)
	if !ok {
		http.Error(w, "the stream is offline", http.StatusNotFound)
		return
	}
	rc := http.NewResponseController(w)
	send := func(b []byte) error {
		rc.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := w.Write(b); err != nil {
			return err
		}
		return rc.Flush()
	}
	m.mu.Lock()
	info := m.info
	m.mu.Unlock()
	p := start.Program
	b := appendFrame(nil, frameHello, relayHello{Program: p.ID, Format: p.Format, ContentType: p.ContentType,
		Discontinuity: start.Discontinuity, Segments: len(start.Segments), Info: info}, nil)
	for _, s := range start.Segments {
		b = appendFrame(b, frameSegment, s.Info(), s.Body())
	}
	sent := map[*encoder]uint64{}
	var title *stream.Title
	pos := reader{next: start.From}
	var lastSeg uint64
	if n := len(start.Segments); n > 0 {
		lastSeg = start.Segments[n-1].Seq
	}
	ping := time.NewTimer(relayPing)
	defer ping.Stop()
	for {
		wait := p.Ring.Wait()
		for len(b) < maxFrameData {
			c, lagged := p.Ring.Get(pos.next)
			if lagged {
				pos.next = p.Ring.StartSeq(m.Options().Burst)
				continue
			}
			if c == nil {
				break
			}
			x := relayChunk{N: pos.next, Dur: c.Dur, Disc: c.Disc, HLS: c.HLS}
			if c.Title != title {
				title = c.Title
				x.Title = &relayTitle{title.Text, title.URL}
			}
			for _, h := range pos.headOf(c, nil) {
				b = appendFrame(b, frameHead, struct{}{}, h)
			}
			b = appendFrame(b, frameChunk, x, c.Data)
			pos.next++
		}
		if !p.Format.Codec.HLS() {
			for _, s := range m.hls.Since(lastSeg) {
				lastSeg = s.Seq
				b = appendFrame(b, frameSegment, s.Info(), s.Body())
			}
		}
		for _, x := range m.renditions() {
			for _, s := range x.r.Since(sent[x]) {
				sent[x] = s.Seq
				b = appendFrame(b, frameRendition, relayRendition{x.kbps, s.Info()}, s.Body())
			}
		}
		if len(b) > 0 {
			if !allowed() || send(b) != nil { // the edge may have been removed
				return
			}
			b = b[:0]
			if cap(b) > 256<<10 {
				b = nil
			}
			ping.Reset(relayPing)
			if p.Ring.Head() != pos.next {
				continue
			}
		}
		select {
		case <-wait:
		case <-p.Done:
			if p.Ring.Head() == pos.next {
				send(appendFrame(nil, frameEnd, relayEnd{p.Reason()}, nil))
				return
			}
		case <-ping.C:
			b = appendFrame(b, framePing, struct{}{}, nil)
		case <-r.Context().Done():
			return
		case <-e.stop:
			return
		}
	}
}
