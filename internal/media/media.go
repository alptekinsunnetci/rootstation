// Package media converts uploaded audio with ffmpeg. It runs in its own
// container, because uploads are untrusted input for a large decoder.
package media

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Job asks for one conversion. Names are relative to the media directory.
type Job struct {
	Source     string `json:"source"` // in uploads/
	Target     string `json:"target"` // in fallback/
	Codec      string `json:"codec"`
	SampleRate int    `json:"sample_rate"`
	Channels   int    `json:"channels"`
	Bitrate    int    `json:"bitrate_kbps"`
}

// Result has Error set when the file itself is the problem, so that the
// caller does not try again.
type Result struct {
	Seconds float64 `json:"seconds"`
	Error   string  `json:"error,omitempty"`
}

const maxSeconds = 3600

type Service struct {
	Dir  string
	slot chan struct{}
}

func New(dir string, parallel int) *Service {
	return &Service{Dir: dir, slot: make(chan struct{}, max(parallel, 1))}
}

func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, "ok\n") })
	mux.HandleFunc("POST /convert", func(w http.ResponseWriter, r *http.Request) {
		var j Job
		if err := json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&j); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case s.slot <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		defer func() { <-s.slot }()
		res, err := s.Convert(r.Context(), j)
		if err != nil {
			slog.Error("conversion", "err", err)
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(res)
	})
	return mux
}

var nameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,120}$`)

func encoderArgs(codec string, rate, channels, kbps int) ([]string, error) {
	if rate < 8000 || rate > 192000 || channels < 1 || channels > 2 || kbps < 0 || kbps > 320 {
		return nil, errors.New("format out of range")
	}
	common := []string{"-map", "0:a:0", "-vn", "-map_metadata", "-1", "-ar", strconv.Itoa(rate), "-ac", strconv.Itoa(channels)}
	switch codec { // FLAC has no bit rate to choose
	case "ogg-flac":
		return append(common, "-c:a", "flac", "-sample_fmt", "s16", "-f", "ogg"), nil
	case "flac":
		return append(common, "-c:a", "flac", "-sample_fmt", "s16", "-f", "flac"), nil
	case "flac-24":
		return append(common, "-c:a", "flac", "-sample_fmt", "s32", "-bits_per_raw_sample", "24", "-f", "flac"), nil
	}
	if kbps < 8 {
		return nil, errors.New("format out of range")
	}
	common = append(common, "-b:a", strconv.Itoa(kbps)+"k")
	switch codec {
	case "vorbis":
		return append(common, "-c:a", "libvorbis", "-f", "ogg"), nil
	case "opus":
		return append(common, "-c:a", "libopus", "-f", "ogg"), nil
	case "mp3":
		return append(common, "-c:a", "libmp3lame", "-id3v2_version", "0", "-write_xing", "0", "-f", "mp3"), nil
	case "aac":
		return append(common, "-c:a", "aac", "-f", "adts"), nil
	}
	return nil, errors.New("unknown codec")
}

// Convert writes the target atomically.
func (s *Service) Convert(ctx context.Context, j Job) (Result, error) {
	if j.Codec == CodecVideo {
		return s.convertVideo(ctx, j)
	}
	enc, err := encoderArgs(j.Codec, j.SampleRate, j.Channels, j.Bitrate)
	if err != nil {
		return Result{Error: err.Error()}, nil
	}
	if !nameRE.MatchString(j.Source) || !nameRE.MatchString(j.Target) {
		return Result{}, errors.New("invalid file name")
	}
	src, dst := filepath.Join(s.Dir, "uploads", j.Source), filepath.Join(s.Dir, "fallback", j.Target)
	if _, err := os.Stat(src); err != nil {
		return Result{Error: "source file is gone"}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	tmp := dst + ".part"
	defer os.Remove(tmp)
	// Only local files: a playlist inside an upload must not make ffmpeg open the network.
	// ffmpeg decodes even a cover picture that nobody asked for. A small file can
	// hold one of gigabytes, so pictures are refused and the memory is limited.
	args := []string{"-c", `ulimit -v 1048576; exec ffmpeg "$@"`, "ffmpeg",
		"-hide_banner", "-nostdin", "-loglevel", "error", "-protocol_whitelist", "file", "-max_pixels", "1", "-t", strconv.Itoa(maxSeconds), "-i", "file:" + src}
	args = append(append(args, enc...), "-y", "-progress", "pipe:1", "file:"+tmp)
	cmd := exec.CommandContext(ctx, "sh", args...)
	var errOut strings.Builder
	cmd.Stderr = &limited{w: &errOut, n: 2000}
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return Result{Error: "conversion took too long"}, nil
	}
	if err != nil {
		var ee *exec.ExitError
		if !errors.As(err, &ee) {
			return Result{}, err
		}
		slog.Warn("ffmpeg refused a file", "output", errOut.String())
		return Result{Error: "the file contains no audio that can be decoded"}, nil
	}
	return finish(out, tmp, dst)
}

// finish takes over a file that ffmpeg has written.
func finish(progress []byte, tmp, dst string) (Result, error) {
	var us int64
	for line := range strings.Lines(string(progress)) {
		if v, ok := strings.CutPrefix(line, "out_time_us="); ok {
			if n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64); err == nil {
				us = n
			}
		}
	}
	sec := float64(us) / 1e6
	if sec < 1 {
		return Result{Error: "the file is shorter than one second"}, nil
	}
	if err := os.Rename(tmp, dst); err != nil {
		return Result{}, fmt.Errorf("store: %w", err)
	}
	return Result{Seconds: sec}, nil
}

type limited struct {
	w io.Writer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if k := min(l.n, len(p)); k > 0 {
		l.w.Write(p[:k])
		l.n -= k
	}
	return len(p), nil
}
