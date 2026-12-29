package engine

import (
	"bufio"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"slices"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/media"
	"rootstation.com/broadcast-server/internal/stream"
)

// encoder keeps one extra HLS quality of a mount running. Nothing here can
// hold up the main stream: the feed drops an encoder that falls behind.
type encoder struct {
	kbps   int
	r      *stream.Rendition
	mount  *mount
	stop   chan struct{}
	status atomic.Pointer[renditionStatus]
}

type renditionStatus struct {
	Kbps int `json:"bitrate_kbps"`
	// State is waiting, running, not_needed (the main stream is no better) or failed.
	State string `json:"state"`
	Error string `json:"error,omitempty"`
}

func (x *encoder) set(state, err string) {
	x.status.Store(&renditionStatus{Kbps: x.kbps, State: state, Error: err})
}

// syncEncoders starts and stops encoders until they match the settings.
func (e *Engine) syncEncoders(m *mount, want []int) {
	if e.cfg.EncoderSocket == "" && !e.cfg.Edge || m.station.cfg.Load().DisableHLS {
		want = nil
	}
	var list []*encoder
	for _, x := range m.renditions() {
		if slices.Contains(want, x.kbps) {
			list = append(list, x)
		} else {
			close(x.stop)
			m.hls.RemoveRendition(x.r)
		}
	}
	for _, k := range want {
		if !slices.ContainsFunc(list, func(x *encoder) bool { return x.kbps == k }) {
			x := &encoder{kbps: k, r: m.hls.AddRendition(k), mount: m, stop: make(chan struct{})}
			x.set("waiting", "")
			list = append(list, x)
			if !e.cfg.Edge { // an edge gets the encoded segments from the main server
				go e.runEncoder(x)
			}
		}
	}
	slices.SortFunc(list, func(a, b *encoder) int { return b.kbps - a.kbps })
	m.encoders.Store(&list)
}

func (m *mount) renditions() []*encoder {
	if l := m.encoders.Load(); l != nil {
		return *l
	}
	return nil
}

func (m *mount) rendition(kbps int) *encoder {
	for _, x := range m.renditions() {
		if x.kbps == kbps {
			return x
		}
	}
	return nil
}

var (
	errIdle      = errors.New("the mount is off the air")
	errNotNeeded = errors.New("the main stream is no better")
	errStopped   = errors.New("stopped")
)

const encoderIdle = 30 * time.Second

func (e *Engine) runEncoder(x *encoder) {
	log := slog.With("mount", x.mount.path(), "bitrate_kbps", x.kbps)
	pause := time.Second
	last := ""
	for {
		start := time.Now()
		err := e.encodeOnce(x, func() {
			x.set("running", "")
			if last != "" {
				log.Info("extra quality is back")
				last = ""
			}
		})
		took := time.Since(start)
		if took > time.Minute {
			pause = time.Second
		}
		wait := pause
		switch {
		case errors.Is(err, errStopped):
			return
		case errors.Is(err, errIdle), errors.Is(err, stream.ErrFeedReplaced):
			x.set("waiting", "")
			if took > 10*time.Second {
				wait = 0 // a new format starts a new run at once
			} else { // unless the source keeps changing it
				pause = min(2*pause, 30*time.Second)
			}
		case errors.Is(err, errNotNeeded):
			x.set("not_needed", "")
			wait = 5 * time.Second
		default:
			x.set("failed", err.Error())
			if err.Error() != last {
				last = err.Error()
				log.Error("extra quality stopped, listeners get the main quality", "err", err)
			}
			pause = min(2*pause, 30*time.Second)
		}
		select {
		case <-x.stop:
			return
		case <-e.stop:
			return
		case <-time.After(wait):
		}
	}
}

// dialEncoder asks the media service for an encoder. Audio goes into the
// connection and comes back out of the reader.
func (e *Engine) dialEncoder(req media.EncodeRequest) (c net.Conn, rd *bufio.Reader, err error) {
	if c, err = net.DialTimeout("unix", e.cfg.EncoderSocket, 3*time.Second); err != nil {
		return nil, nil, errors.New("the media service is not reachable")
	}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if err = json.NewEncoder(c).Encode(req); err != nil {
		return nil, nil, err
	}
	rd = bufio.NewReaderSize(c, 4096)
	line, err := rd.ReadSlice('\n')
	if err != nil {
		return nil, nil, errors.New("the media service does not answer")
	}
	var reply media.EncodeReply
	if err = json.Unmarshal(line, &reply); err != nil {
		return nil, nil, err
	}
	if reply.Error != "" {
		return nil, nil, errors.New(reply.Error)
	}
	return c, rd, c.SetDeadline(time.Time{})
}

// encodeOnce runs one encoder until something ends it.
func (e *Engine) encodeOnce(x *encoder, delivering func()) error {
	// tooLow compares the wanted bit rate with a share of the main one, which is
	// unknown until the first segment is complete.
	tooLow := func(percent int) bool {
		b := x.mount.hls.Playlist().Bandwidth
		return b > 0 && b/100*percent < x.kbps*1000
	}
	feed := x.r.Open()
	defer feed.Close()
	var chunk []byte
	select { // no encoder runs while the mount is off the air
	case <-x.stop:
		return errStopped
	case <-e.stop:
		return errStopped
	case chunk = <-feed.In:
	}
	if tooLow(80) {
		return errNotNeeded
	}
	c, rd, err := e.dialEncoder(media.EncodeRequest{Codec: feed.Format.Codec.String(), Kbps: x.kbps, Name: x.mount.path()})
	if err != nil {
		return err
	}
	defer c.Close()

	done := make(chan error, 1)
	go func() {
		parser := audio.NewParser(feed.Format.Codec)
		buf := make([]byte, 4096)
		first := true
		for {
			n, err := rd.Read(buf)
			parser.Write(buf[:n], func(f audio.Frame) {
				if err == nil {
					err = feed.Write(f)
				}
			})
			if err != nil {
				done <- err
				return
			}
			if first && n > 0 {
				first = false
				delivering()
			}
		}
	}()
	idle := time.NewTimer(encoderIdle)
	defer idle.Stop()
	for {
		c.SetWriteDeadline(time.Now().Add(10 * time.Second))
		if _, err := c.Write(chunk); err != nil {
			return errors.New("the encoder has stopped")
		}
		idle.Reset(encoderIdle)
		var ok bool
		select {
		case <-x.stop:
			return errStopped
		case <-e.stop:
			return errStopped
		case <-idle.C:
			return errIdle
		case <-done:
			if err := feed.Err(); err != nil {
				return err
			}
			return errors.New("the encoder has stopped")
		case chunk, ok = <-feed.In:
			if !ok {
				return feed.Err()
			}
		}
		if tooLow(100) {
			return errNotNeeded
		}
	}
}
