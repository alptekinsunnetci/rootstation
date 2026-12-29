package realtime

import (
	"errors"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/av"
)

// ErrNoStream means that there is nothing to see, or nothing that fits WebRTC.
var ErrNoStream = errors.New("the stream is not available by WebRTC now")

const quiet = 5 * time.Second // without pictures there is no stream

// Stream is what one station sends. Its writers are the encoder's goroutine
// for pictures and another one for sound.
type Stream struct {
	name string

	mu      sync.Mutex
	viewers map[*Viewer]bool
	video   *av.Video
	sound   bool
	line    line
	from    time.Time // time of day of the first picture
	first   int64     // and its time in the stream
	last    time.Time // of a picture
	mixed   int       // pictures left for which B-frames count as present

	closed bool
}

func NewStream(name string) *Stream {
	return &Stream{name: name, viewers: map[*Viewer]bool{}, line: newLine()}
}

// Picture passes on a picture. Its times are those of the encoder.
func (s *Stream) Picture(p *av.Packet, v *av.Video, sound bool) {
	now := time.Now()
	s.mu.Lock()
	defer s.mu.Unlock()
	// Browsers show the pictures of WebRTC in the order in which they arrive.
	// Pictures that need a later one, B-frames, would jump back and forth.
	if !p.Key && p.PTS < s.line.last-s.line.shift && !s.line.wall.IsZero() && p.PTS > s.line.last-s.line.shift-av.Clock {
		s.mixed = 300
	} else if s.mixed > 0 {
		s.mixed--
	}
	at := s.line.at(p.PTS, now)
	if s.from.IsZero() || s.clockOf(at).Sub(now).Abs() > 2*time.Second {
		s.from, s.first = now, at
	}
	s.video, s.sound, s.last = v, sound, now
	if s.mixed > 0 || len(s.viewers) == 0 {
		return
	}
	s.send(&frame{video: true, key: p.Key, at: uint32(at), pts: at, payloads: packPicture(p, v)})
}

// Sound passes on 20 ms of Opus. pts is in the time of the encoder.
func (s *Stream) Sound(pts int64, opus []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.viewers) == 0 || s.mixed > 0 || s.line.wall.IsZero() || len(opus) > payloadSize {
		return
	}
	at := pts + s.line.shift
	if d := at - s.line.last; d < -3*av.Clock || d > 3*av.Clock { // of the encoder before
		return
	}
	s.send(&frame{at: uint32(at * opusClock / av.Clock), pts: at, payloads: [][]byte{opus}})
}

// send is called with the lock held.
func (s *Stream) send(f *frame) {
	for v := range s.viewers {
		select {
		case v.in <- f:
		default:
			for len(v.in) > 0 { // too slow: what is waiting is old anyway
				select {
				case <-v.in:
				default:
				}
			}
			select {
			case v.in <- nil:
			default:
			}
		}
	}
}

func (s *Stream) clockOf(at int64) time.Time {
	return s.from.Add(time.Duration(float64(at-s.first) / av.Clock * float64(time.Second)))
}

// clock returns the time of day that belongs to a time of the stream.
func (s *Stream) clock(at int64) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.clockOf(at)
}

func (s *Stream) format() (v *av.Video, sound bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mixed > 0 || time.Since(s.last) > quiet {
		return nil, false
	}
	return s.video, s.sound
}

// Mixed reports whether the encoder sends B-frames.
func (s *Stream) Mixed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mixed > 0
}

// Ready reports whether viewers can be let in.
func (s *Stream) Ready() bool { v, _ := s.format(); return v != nil }

func (s *Stream) add(v *Viewer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.viewers[v] = true
}

func (s *Stream) drop(v *Viewer) {
	s.mu.Lock()
	delete(s.viewers, v)
	s.mu.Unlock()
}

// Viewers is the number of connections.
func (s *Stream) Viewers() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.viewers)
}

// Watched reports whether somebody is there.
func (s *Stream) Watched() bool { return s.Viewers() > 0 }

// End sends all viewers away.
func (s *Stream) End() {
	s.mu.Lock()
	var list []*Viewer
	for v := range s.viewers {
		list = append(list, v)
	}
	s.mu.Unlock()
	for _, v := range list {
		v.Close()
	}
}
