package videolink

import (
	"time"

	"rootstation.com/broadcast-server/internal/config"
)

// PerViewer is how many requests of one viewer may run at the same time.
const PerViewer = 8

// Allowance limits what one viewer downloads, so that he cannot fill the line
// by asking for the same piece again and again. A minute of the stream may
// come at once, and in the long run twice as much as it has.
type Allowance struct {
	left float64
	last time.Time
}

// Take counts n bytes and reports whether anything was left before. kbps is
// the limit of the station, 0 is the largest possible.
func (a *Allowance) Take(n int64, kbps int, now time.Time) bool {
	if kbps <= 0 || kbps > config.MaxVideoKbps {
		kbps = config.MaxVideoKbps
	}
	perSecond := float64(max(kbps, 4000)) * 125
	if a.last.IsZero() {
		a.left = 60 * perSecond
	} else {
		a.left = min(a.left+now.Sub(a.last).Seconds()*2*perSecond, 60*perSecond)
	}
	a.last = now
	ok := a.left > 0
	a.left -= float64(n)
	return ok
}
