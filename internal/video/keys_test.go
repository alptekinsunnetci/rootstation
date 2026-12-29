//go:build linux

package video

import (
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/config"
)

// A new key only disconnects the encoder that uses the old one.
func TestNewKeysFFmpeg(t *testing.T) {
	t.Parallel()
	r := start(t, snapshot(nil), nil)
	r.encode(r.url("tv1_" + testKey))
	r.wait("on air", func() bool { return r.status().Source })
	since := r.status().SourceFrom
	r.apply(snapshot(func(s *config.Snapshot) { s.Stations[0].Video.SRTPassphrase = testPass }))
	time.Sleep(1500 * time.Millisecond)
	if s := r.status(); !s.Source || !s.SourceFrom.Equal(since) {
		t.Fatalf("making an SRT address ended the stream: %+v", s)
	}
	other, err := auth.HashPassword("another")
	if err != nil {
		t.Fatal(err)
	}
	r.apply(snapshot(func(s *config.Snapshot) {
		s.Stations[0].Video.SRTPassphrase = testPass
		s.Stations[0].SourcePasswordHash = other
	}))
	r.wait("off air", func() bool { return !r.status().Source })
}
