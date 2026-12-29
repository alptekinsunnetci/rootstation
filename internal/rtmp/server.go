package rtmp

import (
	"crypto/rand"
	"errors"
	"io"
	"net"
	"strings"
	"time"
)

// Publisher is a connection whose encoder wants to send a stream.
type Publisher struct {
	App  string // the part of the address behind the host name
	Name string // the stream key, a secret; may have "?..." parameters
	// Encoder is what the program says about itself.
	Encoder string

	c      net.Conn
	r      *reader
	w      *writer
	stream uint32
	pubTx  float64
}

const handshakeSize = 1536

// serverHandshake answers the simple handshake. The variant with digests was
// only needed by the Flash player.
func serverHandshake(c net.Conn, r *reader) error {
	b := make([]byte, 1+handshakeSize)
	if err := r.full(b); err != nil {
		return err
	}
	if b[0] < 3 || b[0] > 31 || b[0] == 6 {
		return ErrProtocol
	}
	out := make([]byte, 1+2*handshakeSize)
	out[0] = 3
	rand.Read(out[9 : 1+handshakeSize])
	copy(out[1+handshakeSize:], b[1:])
	if _, err := c.Write(out); err != nil {
		return err
	}
	return r.full(b[1:]) // some encoders send something else than the exact echo
}

// Accept reads until the encoder names its stream. The caller limits the time
// with a deadline, checks the key and then calls Allow or Refuse.
func Accept(c net.Conn) (*Publisher, error) {
	p := &Publisher{c: c, r: newReader(c), w: newWriter(c)}
	if err := serverHandshake(c, p.r); err != nil {
		return nil, err
	}
	for range 100 { // an encoder needs less than ten messages
		m, err := p.read()
		if err != nil {
			return nil, err
		}
		if m.Type == TypeData {
			p.data(m)
			continue
		}
		name, tx, args, ok := command(m)
		if !ok {
			continue
		}
		str := func(i int) string {
			if i < len(args) {
				s, _ := args[i].(string)
				return s
			}
			return ""
		}
		switch name {
		case "connect":
			if len(args) > 0 {
				if o, ok := args[0].(Object); ok {
					p.App, _ = o["app"].(string)
					p.Encoder, _ = o["flashVer"].(string)
				}
			}
			p.App, _, _ = strings.Cut(strings.Trim(p.App, "/"), "?")
			p.w.number(typeWindow, window)
			p.w.number(typeBandwidth, window, 2)
			p.w.setSize(ourChunks)
			p.reply(0, "_result", tx, []pair{{"fmsVer", "FMS/3,0,1,123"}, {"capabilities", 31}},
				[]pair{{"level", "status"}, {"code", "NetConnection.Connect.Success"}, {"description", "Connection succeeded."}, {"objectEncoding", 0}})
		case "createStream":
			p.reply(0, "_result", tx, nil, 1)
		case "releaseStream", "FCPublish":
			p.reply(0, "_result", tx, nil, nil)
		case "publish":
			p.Name, p.stream, p.pubTx = str(1), m.Stream, tx
			return p, nil
		case "play":
			p.status("error", "NetStream.Play.Failed", "This server only receives streams by RTMP.")
			p.w.w.Flush()
			return nil, errors.New("the client wants to play")
		default:
			if tx != 0 && !strings.HasPrefix(name, "_") && name != "deleteStream" && name != "closeStream" && name != "FCUnpublish" {
				p.reply(0, "_result", tx, nil, nil)
			}
		}
		if err := p.w.w.Flush(); err != nil {
			return nil, err
		}
	}
	return nil, ErrProtocol
}

func command(m *Message) (name string, tx float64, args []any, ok bool) {
	b := m.Body
	if m.Type == typeCmdAMF3 && len(b) > 0 {
		b = b[1:] // a zero byte, then AMF0 again
	} else if m.Type != typeCommand {
		return
	}
	v, _ := decodeAMF(b) // take what could be read
	if len(v) < 2 {
		return
	}
	name, ok = v[0].(string)
	tx, _ = v[1].(float64)
	return name, tx, v[2:], ok
}

func (p *Publisher) reply(stream uint32, values ...any) {
	p.w.message(3, &Message{Type: typeCommand, Stream: stream, Body: encodeAMF(values...)})
}

func (p *Publisher) status(level, code, text string) {
	p.w.message(5, &Message{Type: typeCommand, Stream: max(p.stream, 1), Body: encodeAMF("onStatus", 0, nil,
		[]pair{{"level", level}, {"code", code}, {"description", text}})})
}

// Allow tells the encoder to start.
func (p *Publisher) Allow() error {
	p.w.message(2, &Message{Type: typeControl, Body: []byte{0, 0, 0, 0, 0, byte(max(p.stream, 1))}}) // stream begin
	p.status("status", "NetStream.Publish.Start", "Publishing.")
	p.r.limit = maxMedia
	return p.w.w.Flush()
}

// Refuse tells the encoder why its stream is not wanted. Most show the text.
func (p *Publisher) Refuse(why string) {
	p.status("error", "NetStream.Publish.Denied", why)
	p.w.w.Flush()
}

// read returns the next message above the chunk layer.
func (p *Publisher) read() (*Message, error) {
	for {
		m, err := p.r.next()
		if err != nil {
			return nil, err
		}
		if p.r.total-p.r.acked >= p.r.window/2 {
			p.r.acked = p.r.total
			p.w.number(typeAck, uint32(p.r.total))
			p.c.SetWriteDeadline(time.Now().Add(10 * time.Second))
			if err := p.w.w.Flush(); err != nil {
				return nil, err
			}
		}
		isControl, err := p.r.control(m)
		if err != nil {
			return nil, err
		}
		if !isControl {
			return m, nil
		}
	}
}

func (p *Publisher) data(m *Message) {
	v, _ := decodeAMF(m.Body)
	for _, x := range v {
		if o, ok := x.(Object); ok {
			for _, k := range []string{"encoder", "videoencoder"} {
				if s, ok := o[k].(string); ok && s != "" {
					p.Encoder = s
					return
				}
			}
		}
	}
}

// Read returns the next audio or video message, whose body is an FLV tag, and
// io.EOF when the encoder has ended its stream.
func (p *Publisher) Read() (*Message, error) {
	for {
		m, err := p.read()
		if err != nil {
			return nil, err
		}
		switch m.Type {
		case TypeAudio, TypeVideo:
			if len(m.Body) > 0 {
				return m, nil
			}
		case TypeData:
			p.data(m)
		default:
			switch name, _, _, _ := command(m); name {
			case "deleteStream", "closeStream", "FCUnpublish":
				return nil, io.EOF
			}
		}
	}
}

// Received is the number of bytes from the encoder.
func (p *Publisher) Received() int64 { return int64(p.r.total) }
