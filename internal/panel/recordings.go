package panel

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"time"

	"github.com/jackc/pgx/v5"

	"rootstation.com/broadcast-server/internal/config"
)

// Recordings belong to the video service. The panel only passes on what the
// people of a station do with them.

const (
	maxKeepDays = 3650
	maxRecordGB = 100_000
)

type recording struct {
	ID      string    `json:"id"`
	Title   string    `json:"title"`
	Public  bool      `json:"public"`
	Keep    bool      `json:"keep"`
	Link    string    `json:"link"`
	Began   time.Time `json:"began"`
	Seconds float64   `json:"seconds"`
	Bytes   int64     `json:"bytes"`
	Width   int       `json:"width"`
	Height  int       `json:"height"`
	Done    bool      `json:"done"`
}

var recordingID = regexp.MustCompile(`^\d{8}-\d{6}-[0-9a-f]{8}$`)

// videoOf returns the station in the path and the path of its recordings.
func (c *call) videoOf() (*station, string, error) {
	s, err := c.station(c.S.db)
	if err != nil {
		return nil, "", err
	}
	if s.Kind != config.KindVideo || c.S.video == nil {
		return nil, "", errNotFound
	}
	path := "/v1/recordings/" + s.ID
	if id := c.R.PathValue("recording"); id != "" {
		if !recordingID.MatchString(id) {
			return nil, "", errNotFound
		}
		path += "/" + id
	}
	return s, path, nil
}

func recordingError(err error) error {
	if e := (*engineError)(nil); errors.As(err, &e) {
		switch e.Status {
		case http.StatusNotFound:
			return errNotFound
		case http.StatusConflict:
			return fail(http.StatusConflict, "recording_running", "the recording is still running")
		}
	}
	return err
}

func (c *call) recordingList() error {
	_, path, err := c.videoOf()
	if err != nil {
		return err
	}
	var out struct {
		Recordings []recording `json:"recordings"`
		Bytes      int64       `json:"bytes"`
	}
	if err := c.S.video.do(c.ctx(), "GET", path, nil, &out); err != nil {
		return recordingError(err)
	}
	return c.json(out)
}

func (c *call) recordingChange() error {
	s, path, err := c.videoOf()
	if err != nil {
		return err
	}
	var in struct {
		Title  *string `json:"title,omitempty"`
		Public *bool   `json:"public,omitempty"`
		Keep   *bool   `json:"keep,omitempty"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	body, _ := json.Marshal(in)
	var out recording
	if err := c.S.video.do(c.ctx(), "PATCH", path, body, &out); err != nil {
		return recordingError(err)
	}
	if err := c.audit(c.S.db, "recording_changed", s.ID, map[string]any{"recording": out.ID, "change": in}); err != nil {
		return err
	}
	return c.json(out)
}

func (c *call) recordingDelete() error {
	s, path, err := c.videoOf()
	if err != nil {
		return err
	}
	if err := c.S.video.do(c.ctx(), "DELETE", path, nil, nil); err != nil {
		return recordingError(err)
	}
	if err := c.audit(c.S.db, "recording_deleted", s.ID, map[string]string{"recording": c.R.PathValue("recording")}); err != nil {
		return err
	}
	return c.done()
}

// recordingFile sends the MP4 file, also in parts.
func (c *call) recordingFile() error {
	s, path, err := c.videoOf()
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(c.ctx(), http.MethodGet, "http://video"+path+"/file", nil)
	if err != nil {
		return err
	}
	for _, k := range []string{"Range", "If-Range"} {
		if v := c.R.Header.Get(k); v != "" {
			req.Header.Set(k, v)
		}
	}
	r, err := (&http.Client{Transport: c.S.video.http.Transport}).Do(req) // large files take their time
	if err != nil {
		return err
	}
	defer r.Body.Close()
	if r.StatusCode >= 400 && r.StatusCode != http.StatusRequestedRangeNotSatisfiable {
		return errNotFound
	}
	h := c.W.Header()
	for _, k := range []string{"Content-Type", "Content-Length", "Content-Range", "Accept-Ranges", "Last-Modified"} {
		if v := r.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s-%s.mp4"`, s.ID, c.R.PathValue("recording")[:15]))
	h.Set("Cache-Control", "no-store")
	c.W.WriteHeader(r.StatusCode)
	io.Copy(c.W, r.Body)
	return nil
}

// recordSettings says whether broadcasts are recorded and for how long they stay.
func (c *call) recordSettings() error {
	var in struct {
		Record   bool `json:"record"`
		Publish  bool `json:"publish"`
		KeepDays int  `json:"keep_days"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	if in.KeepDays < 0 || in.KeepDays > maxKeepDays {
		return invalid("recordings can be kept for at most %d days", maxKeepDays)
	}
	err := c.change("recording_settings", func(tx pgx.Tx, s *station) (any, error) {
		if s.Kind != config.KindVideo {
			return nil, errNotFound
		}
		v := *s.Video
		if v.Record, v.Publish, v.KeepDays = in.Record, in.Publish, in.KeepDays; v.Record && v.RecordGB == 0 {
			return nil, fail(http.StatusConflict, "no_record_space", "the administrator has given this station no space for recordings")
		}
		return in, saveVideo(c, tx, s.ID, &v)
	})
	if err != nil {
		return err
	}
	return c.done()
}

func saveVideo(c *call, tx pgx.Tx, id string, v *config.Video) error {
	_, err := tx.Exec(c.ctx(), `UPDATE stations SET video = $2 WHERE id = $1`, id, v)
	return err
}
