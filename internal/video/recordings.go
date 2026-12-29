package video

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"rootstation.com/broadcast-server/internal/stream"
)

// kindRecording marks sessions that watch a recording. They count for the
// limits of the server and the station, but not as viewers of the live stream.
const kindRecording = "recording"

const listedRecordings = 60 // on the public page

// mayWatch finds a complete recording that is public, or whose link the
// visitor knows.
func (s *Service) mayWatch(st *station, id, key string) (recording, bool) {
	r, ok := s.library.get(st.id, id)
	if !ok || !r.Done || !r.Public && subtle.ConstantTimeCompare([]byte(key), []byte(r.Link)) != 1 {
		return recording{}, false
	}
	return r, true
}

func (s *Service) noRecording(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	http.Error(w, "there is no such recording", http.StatusNotFound)
}

// recordingMaster is the address of a recording for players.
func (s *Service) recordingMaster(w http.ResponseWriter, r *request, st *station, id string) {
	key := r.URL.Query().Get("key")
	x, ok := s.mayWatch(st, id, key)
	if !ok {
		s.noRecording(w)
		return
	}
	name := x.ID
	if !x.Public {
		name += "~" + key
	}
	w.Header().Set("Content-Type", playlistType)
	w.Header().Set("Cache-Control", "no-store")
	fmt.Fprintf(w, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-INDEPENDENT-SEGMENTS\n#EXT-X-STREAM-INF:BANDWIDTH=%d,RESOLUTION=%dx%d,CODECS=\"%s\"\n/%s/hls/%s/%s/media.m3u8\n",
		int(float64(x.Bytes)*8/max(x.Seconds, 1)*1.5), x.Width, x.Height, x.Codecs, st.id, s.newSession(), name)
}

func (s *Service) recordingPicture(w http.ResponseWriter, r *request, st *station, id string) {
	x, ok := s.mayWatch(st, id, r.URL.Query().Get("key"))
	if !ok {
		s.noRecording(w)
		return
	}
	b, err := os.ReadFile(s.library.file(&x, ".jpg"))
	if err != nil {
		s.noRecording(w)
		return
	}
	sendPoster(w, b, 3600)
}

// recordingFile serves a file of the HLS form of a recording.
func (s *Service) recordingFile(w *counter, r *request, st *station, sid, name, file string) {
	id, key, _ := strings.Cut(name, "~")
	x, ok := s.mayWatch(st, id, key)
	if !ok {
		s.noRecording(w)
		return
	}
	v, err := s.touch(r, st, sid, kindRecording)
	if err == nil && !s.admit(v) {
		err = errGreedy
	}
	if err != nil {
		s.metrics.rejected.Add(1)
		refusal(w, err)
		return
	}
	r.quiet = !s.snap.Load().Limits.LogHLSRequests
	defer func() { s.sent(v, st, r.bytes) }()
	first, count := 0, 0
	switch {
	case file == "media.m3u8":
		text, err := s.library.playlist(&x)
		if err != nil {
			s.noRecording(w)
			return
		}
		w.Header().Set("Content-Type", playlistType)
		w.Header().Set("Cache-Control", "private, max-age=3600")
		io.WriteString(w, text)
		return
	case file == "init.mp4":
	default:
		a, b, _ := strings.Cut(strings.TrimSuffix(file, ".m4s"), "-")
		var e1, e2 error
		first, e1 = strconv.Atoi(a)
		count, e2 = strconv.Atoi(b)
		if e1 != nil || e2 != nil || count < 1 || !strings.HasSuffix(file, ".m4s") {
			http.NotFound(w, r.Request)
			return
		}
	}
	var f *os.File
	offset, size := int64(0), int64(x.Head)
	if count > 0 {
		f, offset, size, err = s.library.open(&x, first, count)
	} else {
		f, err = os.Open(s.library.file(&x, ".mp4"))
	}
	if err != nil {
		s.noRecording(w)
		return
	}
	defer f.Close()
	if r.Method != http.MethodHead && !s.spend(v, size) { // before, because the size comes from the address
		s.metrics.rejected.Add(1)
		refusal(w, errGreedy)
		return
	}
	w.Header().Set("Content-Type", "video/mp4")
	w.Header().Set("Cache-Control", "private, max-age=3600")
	w.Header().Set("Content-Length", strconv.FormatInt(size, 10))
	if r.Method != http.MethodHead {
		io.Copy(w, io.NewSectionReader(f, offset, size))
	}
}

// shown is what visitors learn about a recording.
type shown struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Began   time.Time `json:"began"`
	Seconds int       `json:"seconds"`
	Width   int       `json:"width"`
	Height  int       `json:"height"`
	Page    string    `json:"page"`
	HLS     string    `json:"hls"`
	Poster  string    `json:"poster,omitempty"`
}

func (s *Service) publicRecordings(st *station) []shown {
	out := []shown{}
	for _, r := range s.library.of(st.id) {
		if r.Done && r.Public && len(out) < listedRecordings {
			out = append(out, s.describe(&r))
		}
	}
	return out
}

func (s *Service) describe(r *recording) shown {
	poster := ""
	if _, err := os.Stat(s.library.file(r, ".jpg")); err == nil {
		poster = "/" + r.Station + "/rec/" + r.ID + ".jpg"
	}
	return shown{Poster: poster, ID: r.ID, Title: r.Title, Began: r.Began, Seconds: int(r.Seconds), Width: r.Width, Height: r.Height,
		Page: "/" + r.Station + "/v/" + r.ID, HLS: "/" + r.Station + "/rec/" + r.ID + ".m3u8"}
}

// Length is the duration as people write it.
func (r shown) Length() string {
	if h := r.Seconds / 3600; h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, r.Seconds/60%60, r.Seconds%60)
	}
	return fmt.Sprintf("%d:%02d", r.Seconds/60, r.Seconds%60)
}

// controlRecordings adds what the panel needs to manage recordings.
func (s *Service) controlRecordings(mux *http.ServeMux) {
	fail := func(w http.ResponseWriter, err error) {
		status, code := http.StatusInternalServerError, "failed"
		switch {
		case errors.Is(err, os.ErrNotExist):
			status, code = http.StatusNotFound, "not_found"
		case errors.Is(err, errRunning):
			status, code = http.StatusConflict, "recording_running"
		}
		writeJSON(w, status, map[string]string{"error": err.Error(), "code": code})
	}
	mux.HandleFunc("GET /v1/recordings/{station}", func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("station")
		writeJSON(w, http.StatusOK, map[string]any{"recordings": s.library.of(id), "bytes": s.library.used(id), "disk_free": diskFree(s.library.dir)})
	})
	mux.HandleFunc("PATCH /v1/recordings/{station}/{id}", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			Title        *string
			Public, Keep *bool
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&in); err != nil {
			answer(w, err)
			return
		}
		x, err := s.library.change(r.PathValue("station"), r.PathValue("id"), func(x *recording) {
			if in.Title != nil {
				x.Title = stream.CleanText(*in.Title, maxTitle)
			}
			if in.Public != nil {
				x.Public = *in.Public
			}
			if in.Keep != nil {
				x.Keep = *in.Keep
			}
		})
		if err != nil {
			fail(w, err)
			return
		}
		writeJSON(w, http.StatusOK, x)
	})
	mux.HandleFunc("DELETE /v1/recordings/{station}/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.library.remove(r.PathValue("station"), r.PathValue("id")); err != nil {
			fail(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("GET /v1/recordings/{station}/{id}/file", func(w http.ResponseWriter, r *http.Request) {
		x, ok := s.library.get(r.PathValue("station"), r.PathValue("id"))
		if !ok || !x.Done {
			fail(w, os.ErrNotExist)
			return
		}
		f, err := os.Open(s.library.file(&x, ".mp4"))
		if err != nil {
			fail(w, err)
			return
		}
		defer f.Close()
		w.Header().Set("Content-Type", "video/mp4")
		http.ServeContent(w, r, "", x.Began, f)
	})
}
