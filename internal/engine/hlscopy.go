package engine

import (
	"errors"
	"log/slog"
	"net"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/media"
	"rootstation.com/broadcast-server/internal/stream"
)

// HLS players take neither Ogg nor bare FLAC. For such a mount the media
// service encodes the sound once as AAC, and the segments are made of that.
// Listeners with a lasting connection still get what the encoder has sent.

const copySilence = 15 * time.Second // then HLS says that it is offline, and players try the other way

func copyKbps(c audio.Codec) int {
	if c == audio.FLAC || c == audio.OggFLAC {
		return 192
	}
	return 128
}

// watchCopy starts the encoder of m if its program needs one.
func (e *Engine) watchCopy(m *mount) {
	p := m.Program()
	if e.cfg.Edge || p == nil || p.Format.Codec.HLS() || m.station.cfg.Load().DisableHLS || m.copying.Swap(true) {
		return
	}
	go func() {
		defer m.copying.Store(false)
		e.runCopy(m, p)
		m.copy.Store(nil)
	}()
}

func (e *Engine) runCopy(m *mount, p *stream.Program) {
	kbps := copyKbps(p.Format.Codec)
	set := func(state, err string) { m.copy.Store(&renditionStatus{Kbps: kbps, State: state, Error: err}) }
	set("waiting", "")
	log := slog.With("mount", m.path(), "bitrate_kbps", kbps)
	last, pause := "", time.Second
	good := time.Now()
	for {
		start := time.Now()
		err := e.copyOnce(m, p, kbps, func() {
			good = time.Now()
			if last != "" {
				log.Info("the HLS copy is back")
				last = ""
			}
			set("running", "")
		})
		if errors.Is(err, errStopped) {
			return
		}
		set("failed", err.Error())
		if err.Error() != last {
			last = err.Error()
			log.Error("no HLS copy, only listeners with a direct connection are served", "err", err)
		}
		if time.Since(good) > copySilence {
			m.hls.Reset()
		}
		if time.Since(start) > time.Minute {
			pause = time.Second
		}
		select {
		case <-p.Done:
			return
		case <-e.stop:
			return
		case <-time.After(pause):
		}
		pause = min(2*pause, 30*time.Second)
	}
}

// copyOnce runs one encoder until it fails or the program is over.
func (e *Engine) copyOnce(m *mount, p *stream.Program, kbps int, delivering func()) error {
	if e.cfg.EncoderSocket == "" {
		return errors.New("the media service is not set up")
	}
	in := audio.FLAC
	if p.Format.Codec.InOgg() {
		in = audio.Ogg
	}
	c, rd, err := e.dialEncoder(media.EncodeRequest{Codec: in.String(), Out: audio.AAC.String(), Kbps: kbps, Name: m.path()})
	if err != nil {
		return err
	}
	defer c.Close()
	over := func() bool { return m.Program() != p || m.station.cfg.Load().DisableHLS }

	done := make(chan struct{})
	go func() {
		defer close(done)
		parser := audio.NewParser(audio.AAC)
		chunker := stream.Chunker{Target: chunkDuration}
		buf := make([]byte, 4096)
		first := true
		for {
			n, err := rd.Read(buf)
			parser.Write(buf[:n], func(f audio.Frame) {
				for _, ch := range chunker.Add(f) {
					if ch == nil || over() {
						continue
					}
					ch.Title, ch.Disc = m.Title(), first
					if m.hls.Add(ch); first {
						first = false
						delivering()
					}
				}
			})
			if err != nil {
				return
			}
		}
	}()
	gone := errors.New("the encoder has stopped")
	r := reader{next: p.Ring.Head()}
	for {
		wait := p.Ring.Wait()
		for {
			ch, lagged := p.Ring.Get(r.next)
			if lagged {
				r.next = p.Ring.Head()
				continue
			}
			if ch == nil {
				break
			}
			r.next++
			bufs := net.Buffers(append(r.headOf(ch, nil), ch.Data))
			c.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if _, err := bufs.WriteTo(c); err != nil {
				return gone
			}
		}
		select {
		case <-wait:
		case <-done:
			return gone
		case <-p.Done:
			return errStopped
		case <-e.stop:
			return errStopped
		}
		if over() {
			return errStopped
		}
	}
}

// reader is a position in a program. It knows which stream headers its
// decoder has got.
type reader struct {
	next uint64
	head *audio.Head
}

// headOf appends the headers that must come before c, if there are any. In an
// Ogg stream they may come again at any place and begin a new stream there.
func (r *reader) headOf(c *stream.Chunk, v [][]byte) [][]byte {
	if c.Head == r.head {
		return v
	}
	if c.Head != nil && (r.head == nil || c.Format.Codec.InOgg()) {
		v = append(v, c.Head.Data)
	}
	r.head = c.Head
	return v
}
