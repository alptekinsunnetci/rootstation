// Package srt receives streams by SRT, the protocol of the draft
// draft-sharabayko-srt: UDP with retransmission of lost packets, and with
// encryption. It is a listener for live streams from version 1.3 on and has
// nothing for sending, files or groups. All input is untrusted.
package srt

import (
	"encoding/binary"
	"errors"
	"slices"
)

const (
	headerSize = 16
	maxPacket  = 1500

	typeHandshake = 0
	typeKeepAlive = 1
	typeACK       = 2
	typeNAK       = 3
	typeShutdown  = 5
	typeACKACK    = 6
	typeDrop      = 7
	typeUser      = 0x7FFF

	induction  = 1
	conclusion = 0xFFFFFFFF
	magic      = 0x4A17

	extHSReq      = 1
	extHSRsp      = 2
	extKMReq      = 3
	extKMRsp      = 4
	extStreamID   = 5
	extCongestion = 6
	extFilter     = 7
	extGroup      = 8

	flagTSBPDSnd    = 0x01
	flagTSBPDRcv    = 0x02
	flagCrypt       = 0x04
	flagTooLateDrop = 0x08
	flagPeriodicNAK = 0x10
	flagRexmit      = 0x20
	flagStream      = 0x40

	ourVersion = 0x00010500
	minVersion = 0x00010300
	seqMask    = 0x7FFFFFFF
)

// Reasons for a refusal, as they go over the wire.
const (
	RejectResource   = 1003
	RejectVersion    = 1008
	RejectSecret     = 1010 // the passphrase is wrong
	RejectUnsecure   = 1011 // there is none
	RejectMessageAPI = 1012
	RejectCongestion = 1013
	RejectFilter     = 1014
	RejectGroup      = 1015
	RejectForbidden  = 2403
	RejectNotFound   = 2404
	RejectOverload   = 2402
)

var errPacket = errors.New("damaged SRT packet")

var be = binary.BigEndian

// seqDiff is a-b for sequence numbers of 31 bits.
func seqDiff(a, b uint32) int { return int(int32((a-b)<<1) >> 1) }

func seqAdd(a uint32, n int) uint32 { return (a + uint32(n)) & seqMask }

// controlPacket begins a control packet; the caller appends its content.
func controlPacket(kind, sub uint16, info, time, to uint32) []byte {
	b := make([]byte, 0, 80)
	b = be.AppendUint32(b, 1<<31|uint32(kind)<<16|uint32(sub))
	b = be.AppendUint32(b, info)
	b = be.AppendUint32(b, time)
	return be.AppendUint32(b, to)
}

// handshake is the content of a handshake packet.
type handshake struct {
	version    uint32
	encryption uint16
	field      uint16
	isn        uint32
	mtu, flow  uint32
	kind       uint32
	id, cookie uint32
	peer       [16]byte
	ext        []extension
}

type extension struct {
	kind uint16
	data []byte
}

func parseHandshake(b []byte) (*handshake, error) {
	if len(b) < 48 {
		return nil, errPacket
	}
	h := &handshake{version: be.Uint32(b), encryption: be.Uint16(b[4:]), field: be.Uint16(b[6:]), isn: be.Uint32(b[8:]), mtu: be.Uint32(b[12:]),
		flow: be.Uint32(b[16:]), kind: be.Uint32(b[20:]), id: be.Uint32(b[24:]), cookie: be.Uint32(b[28:])}
	b = b[48:]
	if h.kind != conclusion || h.version < 5 {
		return h, nil
	}
	for len(b) >= 4 {
		n := int(be.Uint16(b[2:])) * 4
		if len(b)-4 < n || len(h.ext) > 16 {
			return nil, errPacket
		}
		h.ext = append(h.ext, extension{be.Uint16(b), b[4 : 4+n]})
		b = b[4+n:]
	}
	return h, nil
}

func (h *handshake) append(b []byte) []byte {
	b = be.AppendUint32(b, h.version)
	b = be.AppendUint16(b, h.encryption)
	b = be.AppendUint16(b, h.field)
	for _, v := range []uint32{h.isn, h.mtu, h.flow, h.kind, h.id, h.cookie} {
		b = be.AppendUint32(b, v)
	}
	b = append(b, h.peer[:]...)
	for _, x := range h.ext {
		b = be.AppendUint16(b, x.kind)
		b = be.AppendUint16(b, uint16(len(x.data)/4))
		b = append(b, x.data...)
	}
	return b
}

func (h *handshake) find(kind uint16) []byte {
	for _, x := range h.ext {
		if x.kind == kind {
			return x.data
		}
	}
	return nil
}

// text reads a string of an extension: every word of it is turned round.
func text(b []byte) string {
	b = slices.Clone(b)
	for i := 0; i+4 <= len(b); i += 4 {
		slices.Reverse(b[i : i+4])
	}
	for len(b) > 0 && b[len(b)-1] == 0 {
		b = b[:len(b)-1]
	}
	return string(b)
}

// span is a range of sequence numbers with both ends.
type span struct{ from, to uint32 }

func appendSpan(b []byte, s span) []byte {
	if s.from == s.to {
		return be.AppendUint32(b, s.from)
	}
	return be.AppendUint32(be.AppendUint32(b, 1<<31|s.from), s.to)
}
