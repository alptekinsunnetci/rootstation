// Package transcode makes smaller versions of a video stream with ffmpeg. The
// server runs in a container of its own without a network, because it decodes
// untrusted input and may use much of the processor. The video service talks
// to it over a unix socket.
//
// The client sends one JSON line and then the stream as FLV. It gets one JSON
// line and then blocks: a byte with the number of the output, the length in
// four bytes, and a piece of the FLV stream of that output. For a picture it
// sends the beginning of a fragmented MP4 instead, and the answer after the
// line is just the JPEG file. Sound for WebRTC comes back as an Ogg stream.
package transcode

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"time"
)

// Socket is the name of the socket in the folder that both services share.
const Socket = "transcode.sock"

const (
	maxBlock   = 64 << 10
	greeting   = 5 * time.Second
	MaxOutputs = 4
)

// Output is one quality.
type Output struct {
	Height int `json:"height"`
	Kbps   int `json:"kbps"`
}

// Request is the first line of the client.
type Request struct {
	Name    string   `json:"name"` // for the log
	Outputs []Output `json:"outputs,omitempty"`
	Picture int      `json:"picture,omitempty"` // instead of outputs: a JPEG of this width
	Opus    bool     `json:"opus,omitempty"`    // instead of outputs: only the sound, as Opus
}

type reply struct {
	Error string `json:"error,omitempty"`
}

// Heights are the qualities that a station can offer, the best first.
var Heights = []int{1080, 720, 480, 360}

// Kbps is the bit rate for a height, chosen for sports and games as well as for talks.
func Kbps(height int, fps float64) int {
	k := map[int]int{1080: 4500, 720: 2500, 480: 1200, 360: 700}[height]
	if fps > 35 {
		k = k * 14 / 10
	}
	return k
}

func (r *Request) check() error {
	if r.Opus {
		if r.Picture != 0 || len(r.Outputs) > 0 {
			return errors.New("unsupported request")
		}
		return nil
	}
	if r.Picture != 0 {
		if r.Picture < 16 || r.Picture > 1920 || len(r.Outputs) > 0 {
			return errors.New("unsupported picture")
		}
		return nil
	}
	if len(r.Outputs) == 0 || len(r.Outputs) > MaxOutputs {
		return errors.New("unsupported number of outputs")
	}
	last := 1 << 30
	for _, o := range r.Outputs {
		if o.Height%2 != 0 || o.Height < 90 || o.Height > 2160 || o.Height >= last || o.Kbps < 50 || o.Kbps > 50_000 {
			return errors.New("unsupported output")
		}
		last = o.Height
	}
	return nil
}

// Dial starts a job.
func Dial(path string, q Request) (*Conn, error) {
	c, err := net.DialTimeout("unix", path, 2*time.Second)
	if err != nil {
		return nil, err
	}
	c.SetDeadline(time.Now().Add(greeting))
	rd := bufio.NewReaderSize(c, maxBlock)
	var a reply
	if err = json.NewEncoder(c).Encode(q); err == nil {
		var line []byte
		if line, err = rd.ReadSlice('\n'); err == nil {
			err = json.Unmarshal(line, &a)
		}
	}
	if err == nil && a.Error != "" {
		err = errors.New(a.Error)
	}
	if err != nil {
		c.Close()
		return nil, err
	}
	c.SetDeadline(time.Time{})
	return &Conn{UnixConn: c.(*net.UnixConn), rd: rd}, nil
}

// Conn is a running job. What is written to it goes to ffmpeg; CloseWrite ends the input.
type Conn struct {
	*net.UnixConn
	rd *bufio.Reader

	half    []byte // a packet that goes on in the next page
	sound   [][]byte
	soundAt int64
}

// Next reads the next block into b, which has room for the largest one.
func (c *Conn) Next(b []byte) (output int, data []byte, err error) {
	var h [5]byte
	if _, err = io.ReadFull(c.rd, h[:]); err != nil {
		return
	}
	n := int(binary.BigEndian.Uint32(h[1:]))
	if n > len(b) {
		return 0, nil, errors.New("block too long")
	}
	_, err = io.ReadFull(c.rd, b[:n])
	return int(h[0]), b[:n], err
}

// Picture reads the JPEG file.
func (c *Conn) Picture() ([]byte, error) { return io.ReadAll(io.LimitReader(c.rd, 4<<20)) }

const opusFrame = 960 // samples of 20 ms

// Sound returns the next 20 ms of Opus and their time since the first sound
// that was sent, in samples of 48 kHz.
func (c *Conn) Sound() (at int64, data []byte, err error) {
	for len(c.sound) == 0 {
		if err := c.page(); err != nil {
			return 0, nil, err
		}
	}
	at, data = c.soundAt, c.sound[0]
	c.sound, c.soundAt = c.sound[1:], at+opusFrame
	return at, data, nil
}

// page reads one page of the Ogg stream.
func (c *Conn) page() error {
	var h [27]byte
	if _, err := io.ReadFull(c.rd, h[:]); err != nil {
		return err
	}
	if string(h[:4]) != "OggS" {
		return errors.New("no Ogg stream")
	}
	sizes := make([]byte, h[26])
	if _, err := io.ReadFull(c.rd, sizes); err != nil {
		return err
	}
	var list [][]byte
	for _, n := range sizes {
		b := make([]byte, n)
		if _, err := io.ReadFull(c.rd, b); err != nil {
			return err
		}
		if c.half = append(c.half, b...); n < 255 {
			list, c.half = append(list, c.half), nil
		} else if len(c.half) > maxBlock {
			return errors.New("packet too long")
		}
	}
	granule := int64(binary.LittleEndian.Uint64(h[6:]))
	if granule <= 0 { // the headers
		return nil
	}
	c.sound, c.soundAt = list, granule-int64(len(list))*opusFrame
	return nil
}
