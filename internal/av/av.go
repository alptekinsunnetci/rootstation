// Package av understands the formats inside of a video stream: H.264 and AAC
// as they come in FLV tags or MPEG transport streams, and fragmented MP4 as
// browsers play it. It never decodes pictures or sound. All input is untrusted.
package av

import (
	"errors"
	"fmt"
)

// Clock is the resolution of all times in this package: ticks per second.
const Clock = 90000

// ErrFormat is returned for data that is not what it claims to be.
var ErrFormat = errors.New("damaged audio or video data")

// ErrCodec is returned for formats other than H.264 and AAC.
var ErrCodec = errors.New("only H.264 video and AAC audio are supported")

// Packet is one picture or one block of sound.
type Packet struct {
	Video    bool
	Key      bool   // decoding can start here
	DTS, PTS int64  // decoding and presentation time in ticks
	Data     []byte // H.264: NAL units, each behind its length in 4 bytes; AAC: one frame without header
}

// Video describes H.264 pictures.
type Video struct {
	SPS, PPS                  []byte
	Width, Height             int
	FPS                       float64 // 0 if the stream does not say it
	Profile, Compat, Level    byte
	SARWidth, SARHeight       int
	chroma, luma8, chroma8    byte // for the high profiles
	Primaries, Transfer, Matr byte
	FullRange, HasColour      bool
}

// Codec is the name for browsers.
func (v *Video) Codec() string { return fmt.Sprintf("avc1.%02x%02x%02x", v.Profile, v.Compat, v.Level) }

// Same reports whether pictures of both can follow each other without a new header.
func (v *Video) Same(o *Video) bool {
	return v != nil && o != nil && string(v.SPS) == string(o.SPS) && string(v.PPS) == string(o.PPS)
}

// Audio describes AAC sound.
type Audio struct {
	Config   []byte // AudioSpecificConfig
	Object   int    // 2: AAC-LC, 5: HE-AAC, 29: HE-AAC v2
	Rate     int    // of the core, which counts the samples of a frame
	Channels int
	Samples  int // per frame
}

func (a *Audio) Codec() string { return fmt.Sprintf("mp4a.40.%d", a.Object) }

func (a *Audio) Same(o *Audio) bool {
	return a == o || a != nil && o != nil && string(a.Config) == string(o.Config)
}
