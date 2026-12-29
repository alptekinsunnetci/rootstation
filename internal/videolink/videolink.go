// Package videolink is what the engine and the video service agree on. The
// engine holds the public ports and the certificates; it passes everything
// about video on over unix sockets, together with who is asking.
package videolink

import (
	"bufio"
	"encoding/binary"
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
	SRTSocket     = "srt.sock"     // datagrams of encoders, see Datagram
)

// LivePath tells the engine, on the public socket, which stations are on air.
const LivePath = "/.live"

// Headers of requests from the engine. It replaces them if a visitor sends them.
const (
	ClientHeader = "X-Rsbs-Client" // address and port of the visitor
	ServerHeader = "X-Rsbs-Server" // address and port that the visitor has reached
	SecureHeader = "X-Rsbs-Secure"
	EdgeHeader   = "X-Rsbs-Edge"  // id of the edge server that asks, see EdgePath
	EdgesHeader  = "X-Rsbs-Edges" // base addresses of the edge servers, for pages
	AddrsHeader  = "X-Rsbs-Addrs" // where the visitor can send UDP to, for WebRTC
)

// EdgePath begins what only edge servers may ask on the public socket:
//
//	POST open  EdgeOpen; the status says whether the viewer may watch
//	POST seen  a list of EdgeSeen; the answer is a list of such status codes, 404 for a session that does not exist
//	GET  live/{station}/{quality}/{file}
const EdgePath = "/.edge/"

// EdgeOpen asks for a viewer who comes to an edge server.
type EdgeOpen struct {
	Station string         `json:"station"`
	Session string         `json:"session"`
	Client  netip.AddrPort `json:"client"`
	Server  string         `json:"server"` // that the viewer has reached
	Agent   string         `json:"agent"`
	Path    string         `json:"path"` // for the record, without the session
}

// EdgeSeen says that a viewer was there since the last report, and what he got.
type EdgeSeen struct {
	Station string     `json:"s"`
	Session string     `json:"i"`
	Client  netip.Addr `json:"c"`
	Bytes   int64      `json:"b"`
}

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

// Datagram is one UDP packet of SRT or WebRTC on its way between the engine and the
// video service.
type Datagram struct {
	Peer   netip.AddrPort // where it came from, or goes to
	Client netip.AddrPort // the encoder; differs from Peer behind a proxy
	Server netip.AddrPort // our side
	Data   []byte
}

const (
	maxDatagram = 2048
	addrSize    = 18
	headSize    = 2 + 3*addrSize
)

// AppendDatagram writes d to b.
func AppendDatagram(b []byte, d Datagram) []byte {
	b = binary.BigEndian.AppendUint16(b, uint16(len(d.Data)))
	for _, a := range []netip.AddrPort{d.Peer, d.Client, d.Server} {
		ip := a.Addr().As16()
		b = binary.BigEndian.AppendUint16(append(b, ip[:]...), a.Port())
	}
	return append(b, d.Data...)
}

// ReadDatagram reads the next one. Its data is only valid until the next call.
func ReadDatagram(r *bufio.Reader) (d Datagram, err error) {
	h, err := r.Peek(headSize)
	if err != nil {
		return d, err
	}
	n := int(binary.BigEndian.Uint16(h))
	if n > maxDatagram {
		return d, errors.New("datagram too long")
	}
	for i, a := range []*netip.AddrPort{&d.Peer, &d.Client, &d.Server} {
		x := h[2+i*addrSize:]
		*a = netip.AddrPortFrom(netip.AddrFrom16([16]byte(x[:16])).Unmap(), binary.BigEndian.Uint16(x[16:]))
	}
	b, err := r.Peek(headSize + n)
	if err != nil {
		return d, err
	}
	d.Data = b[headSize:]
	_, err = r.Discard(headSize + n)
	return d, err
}

// DatagramReader has room for the longest datagram.
func DatagramReader(r io.Reader) *bufio.Reader { return bufio.NewReaderSize(r, 256<<10) }
