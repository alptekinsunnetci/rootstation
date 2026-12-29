// Package rtmp speaks the Real-Time Messaging Protocol, written from Adobe's
// public specification 1.0. It receives streams of encoders and sends streams
// to other servers. Everything a peer sends is untrusted and limited in size.
package rtmp

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Message types.
const (
	typeChunkSize = 1
	typeAbort     = 2
	typeAck       = 3
	typeControl   = 4
	typeWindow    = 5
	typeBandwidth = 6
	TypeAudio     = 8
	TypeVideo     = 9
	typeDataAMF3  = 15
	typeCmdAMF3   = 17
	TypeData      = 18
	typeCommand   = 20
)

const (
	maxCommand  = 64 << 10 // before a publisher has shown its key, and for commands
	maxMedia    = 8 << 20  // one picture
	maxStreams  = 16       // chunk streams at the same time
	firstChunks = 128      // chunk size until a peer changes it
	ourChunks   = 4096
	window      = 2500000
)

// ErrProtocol is returned for anything that is not RTMP.
var ErrProtocol = errors.New("not a valid RTMP stream")

// Message is one complete RTMP message.
type Message struct {
	Type   uint8
	Stream uint32
	Time   uint32 // milliseconds, starts again after 49 days
	Body   []byte
}

type chunkStream struct {
	time, delta uint32
	ext         bool // the time stands in an extra field
	extValue    uint32
	length      int
	kind        uint8
	stream      uint32
	body        []byte
	open        bool // body is not complete
	known       bool
}

type reader struct {
	r       *bufio.Reader
	size    int
	limit   int // largest audio or video message
	streams map[uint32]*chunkStream

	total, acked uint64 // bytes, for acknowledgements
	window       uint64
}

func newReader(r io.Reader) *reader {
	return &reader{r: bufio.NewReaderSize(r, 32<<10), size: firstChunks, limit: maxCommand, streams: map[uint32]*chunkStream{}, window: window}
}

func (r *reader) full(b []byte) error {
	n, err := io.ReadFull(r.r, b)
	r.total += uint64(n)
	if err == io.EOF { // that is kept for a proper end
		err = io.ErrUnexpectedEOF
	}
	return err
}

func uint24(b []byte) uint32 { return uint32(b[0])<<16 | uint32(b[1])<<8 | uint32(b[2]) }

// next returns the next message, control messages of the chunk layer included.
func (r *reader) next() (*Message, error) {
	for {
		m, err := r.chunk()
		if m != nil || err != nil {
			return m, err
		}
	}
}

// chunk reads one chunk and returns a message if it was the last one of it.
func (r *reader) chunk() (*Message, error) {
	var h [11]byte
	if err := r.full(h[:1]); err != nil {
		return nil, err
	}
	format, id := h[0]>>6, uint32(h[0]&63)
	switch id {
	case 0:
		if err := r.full(h[:1]); err != nil {
			return nil, err
		}
		id = 64 + uint32(h[0])
	case 1:
		if err := r.full(h[:2]); err != nil {
			return nil, err
		}
		id = 64 + uint32(h[0]) + uint32(h[1])<<8
	}
	s := r.streams[id]
	if s == nil {
		if len(r.streams) >= maxStreams {
			return nil, ErrProtocol
		}
		s = &chunkStream{}
		r.streams[id] = s
	}
	if format != 0 && !s.known {
		// Some encoders begin a chunk stream with a type 1 header. Its time
		// then counts from zero.
		if format != 1 {
			return nil, ErrProtocol
		}
	}
	if format < 3 {
		if s.open { // a new message although the last one is not complete
			s.open, s.body = false, nil
		}
		n := []int{11, 7, 3}[format]
		if err := r.full(h[:n]); err != nil {
			return nil, err
		}
		t := uint24(h[:])
		if format < 2 {
			s.length, s.kind = int(uint24(h[3:])), h[6]
		}
		if format == 0 {
			s.stream = binary.LittleEndian.Uint32(h[7:])
		}
		if s.ext = t == 0xFFFFFF; s.ext {
			if err := r.full(h[:4]); err != nil {
				return nil, err
			}
			t = binary.BigEndian.Uint32(h[:])
			s.extValue = t
		}
		if format == 0 {
			s.time, s.delta = t, 0
		} else {
			s.delta = t
			s.time += t
		}
		s.known = true
	} else {
		if s.ext { // most senders repeat the field, some do not
			b, err := r.r.Peek(4)
			if err != nil {
				return nil, io.ErrUnexpectedEOF
			}
			if binary.BigEndian.Uint32(b) == s.extValue {
				r.full(h[:4])
			}
		}
		if !s.open {
			s.time += s.delta
		}
	}
	if !s.open {
		limit := maxCommand
		if s.kind == TypeAudio || s.kind == TypeVideo {
			limit = r.limit
		}
		if s.length > limit {
			return nil, fmt.Errorf("%w: a message of %d bytes is too large", ErrProtocol, s.length)
		}
		s.open = true
		s.body = make([]byte, 0, min(s.length, 64<<10)) // grows with what really arrives
	}
	n, at := min(s.length-len(s.body), r.size), len(s.body)
	for left := n; left > 0; {
		k := min(left, 64<<10)
		s.body = append(s.body, make([]byte, k)...)
		if err := r.full(s.body[len(s.body)-k:]); err != nil {
			return nil, err
		}
		left -= k
	}
	if at+n < s.length {
		return nil, nil
	}
	m := &Message{Type: s.kind, Stream: s.stream, Time: s.time, Body: s.body}
	s.open, s.body = false, nil
	return m, nil
}

// control handles messages of the chunk layer. It reports whether m was one.
func (r *reader) control(m *Message) (bool, error) {
	switch m.Type {
	case typeChunkSize:
		if len(m.Body) < 4 {
			return true, ErrProtocol
		}
		n := binary.BigEndian.Uint32(m.Body)
		if n < 1 || n > 0x7FFFFFFF {
			return true, ErrProtocol
		}
		r.size = int(min(n, 0xFFFFFF))
	case typeAbort:
		if len(m.Body) < 4 {
			return true, ErrProtocol
		}
		if s := r.streams[binary.BigEndian.Uint32(m.Body)]; s != nil {
			s.open, s.body = false, nil
		}
	case typeWindow:
		if len(m.Body) < 4 {
			return true, ErrProtocol
		}
		r.window = uint64(max(binary.BigEndian.Uint32(m.Body), 1<<16))
	case typeAck, typeControl, typeBandwidth:
	default:
		return false, nil
	}
	return true, nil
}

type writer struct {
	w    *bufio.Writer
	size int
}

func newWriter(w io.Writer) *writer {
	return &writer{w: bufio.NewWriterSize(w, 16<<10), size: firstChunks}
}

// message writes m on one chunk stream and leaves it in the buffer.
func (w *writer) message(id uint8, m *Message) error {
	h := make([]byte, 0, 16)
	t := min(m.Time, 0xFFFFFF)
	h = append(h, id, byte(t>>16), byte(t>>8), byte(t), byte(len(m.Body)>>16), byte(len(m.Body)>>8), byte(len(m.Body)), m.Type)
	h = binary.LittleEndian.AppendUint32(h, m.Stream)
	if t == 0xFFFFFF {
		h = binary.BigEndian.AppendUint32(h, m.Time)
	}
	w.w.Write(h)
	for b := m.Body; ; {
		n := min(len(b), w.size)
		w.w.Write(b[:n])
		if b = b[n:]; len(b) == 0 {
			break
		}
		w.w.WriteByte(3<<6 | id)
		if t == 0xFFFFFF {
			w.w.Write(binary.BigEndian.AppendUint32(nil, m.Time))
		}
	}
	return nil // errors of a bufio.Writer show at Flush
}

func (w *writer) number(kind uint8, n uint32, more ...byte) {
	w.message(2, &Message{Type: kind, Body: append(binary.BigEndian.AppendUint32(nil, n), more...)})
}

// setSize announces a larger chunk size and uses it.
func (w *writer) setSize(n int) {
	w.number(typeChunkSize, uint32(n))
	w.size = n
}
