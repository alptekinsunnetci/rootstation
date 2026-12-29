package engine

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/events"
)

// A large download may take longer than the time limit, as long as it moves.
func TestLongDownload(t *testing.T) {
	for _, extend := range []bool{true, false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			setTimes(w, 400*time.Millisecond)
			rec := &recorder{ResponseWriter: w, access: &events.Access{}}
			if extend {
				rec.extend = 400 * time.Millisecond
			}
			for range 12 {
				rec.Write(make([]byte, 1000))
				http.NewResponseController(rec).Flush()
				time.Sleep(100 * time.Millisecond)
			}
		}))
		a, err := http.Get(srv.URL)
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(a.Body)
		if whole := err == nil && len(b) == 12_000; whole != extend {
			t.Errorf("extend %v: %d bytes, %v", extend, len(b), err)
		}
		a.Body.Close()
		srv.Close()
	}
}
