// Package videolink is what the engine and the video service agree on. The
// engine holds the public ports and the certificates; it passes everything
// about video on over unix sockets, together with who is asking.
package videolink

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/netip"
)

// Sockets in the folder that both services share.
const (
	PublicSocket  = "public.sock"  // HTTP of viewers
	IngestSocket  = "ingest.sock"  // RTMP of encoders
	ControlSocket = "control.sock" // for the panel
)

// LivePath tells the engine, on the public socket, which stations are on air.
const LivePath = "/.live"

// Headers of requests from the engine. It replaces them if a visitor sends them.
const (
	ClientHeader = "X-Rsbs-Client" // address and port of the visitor
	ServerHeader = "X-Rsbs-Server" // address and port that the visitor has reached
	SecureHeader = "X-Rsbs-Secure"
)

// Hello is the first line of a connection to the ingest socket.
type Hello struct {
	Client netip.AddrPort `json:"client"`
	Server netip.AddrPort `json:"server"`
	Secure bool           `json:"secure"`
}

const maxHello = 512

// WriteHello introduces a connection.
func WriteHello(w io.Writer, h Hello) error {
	b, err := json.Marshal(h)
	if err == nil {
		_, err = w.Write(append(b, '\n'))
	}
	return err
}

// Conn is a connection of an encoder, seen from the video service.
type Conn struct {
	net.Conn
	Hello
	r *bufio.Reader
}

func (c *Conn) Read(b []byte) (int, error) { return c.r.Read(b) }

// ReadHello waits for the introduction. The caller sets a deadline.
func ReadHello(c net.Conn) (*Conn, error) {
	r := bufio.NewReaderSize(c, maxHello)
	line, err := r.ReadSlice('\n')
	if err != nil {
		return nil, err
	}
	x := &Conn{Conn: c, r: r}
	if err := json.Unmarshal(line, &x.Hello); err != nil {
		return nil, err
	}
	if !x.Client.IsValid() {
		return nil, errors.New("the engine did not name the encoder")
	}
	return x, nil
}
