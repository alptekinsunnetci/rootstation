package media

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// CodecVideo asks for the backup video of a video station: H.264 and AAC in an
// FLV file that can be sent as it is. A picture becomes a short silent video.
const CodecVideo = "video"

const (
	maxVideoSeconds = 600
	stillSeconds    = 10
	videoTime       = 10 * time.Minute // of the conversion
)

func (s *Service) convertVideo(ctx context.Context, j Job) (Result, error) {
	if !nameRE.MatchString(j.Source) || !nameRE.MatchString(j.Target) {
		return Result{}, errors.New("invalid file name")
	}
	src, dst := filepath.Join(s.Dir, "uploads", j.Source), filepath.Join(s.Dir, "fallback", j.Target)
	f, err := os.Open(src)
	if err != nil {
		return Result{Error: "source file is gone"}, nil
	}
	head := make([]byte, 512)
	n, _ := io.ReadFull(f, head)
	f.Close()
	ctx, cancel := context.WithTimeout(ctx, videoTime)
	defer cancel()
	tmp := dst + ".part"
	defer os.Remove(tmp)
	run := func(args ...string) ([]byte, error) {
		cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", `ulimit -v 6291456; exec nice -n 10 ffmpeg "$@"`, "ffmpeg", "-hide_banner", "-nostdin", "-loglevel", "error"}, args...)...)
		var errOut strings.Builder
		cmd.Stderr = &limited{w: &errOut, n: 2000}
		out, err := cmd.Output()
		if err != nil && ctx.Err() == nil {
			slog.Warn("ffmpeg refused a video", "output", errOut.String())
		}
		return out, err
	}
	in, seconds := []string{"-protocol_whitelist", "file", "-max_pixels", "40000000", "-threads", "2"}, maxVideoSeconds
	switch http.DetectContentType(head[:n]) {
	case "image/png", "image/jpeg", "image/webp", "image/bmp", "image/gif":
		in, seconds = append(in, "-loop", "1", "-framerate", "30", "-f", "image2", "-pattern_type", "none"), stillSeconds
	}
	in = append(in, "-t", strconv.Itoa(seconds), "-i", "file:"+src)
	// Silence is there for files without sound; it is as long as the picture.
	silence := []string{"-f", "lavfi", "-t", strconv.Itoa(seconds), "-i", "anullsrc=r=48000:cl=stereo"}
	enc := []string{"-map_metadata", "-1", "-vf", "scale=1280:720:force_original_aspect_ratio=decrease,pad=1280:720:(ow-iw)/2:(oh-ih)/2,setsar=1,fps=30,format=yuv420p",
		"-c:v", "libx264", "-preset", "veryfast", "-threads", "4", "-b:v", "2500k", "-maxrate", "2800k", "-bufsize", "5000k", "-bf", "0", "-g", "60", "-keyint_min", "60", "-sc_threshold", "0",
		"-c:a", "aac", "-b:a", "128k", "-ar", "48000", "-ac", "2", "-shortest", "-flvflags", "no_duration_filesize", "-f", "flv", "-y", "-progress", "pipe:1", "file:" + tmp}
	out, err := run(append(append(append([]string{}, in...), "-map", "0:v:0", "-map", "0:a:0"), enc...)...)
	if err != nil && ctx.Err() == nil {
		out, err = run(append(append(append(append([]string{}, in...), silence...), "-map", "0:v:0", "-map", "1:a:0"), enc...)...)
	}
	if ctx.Err() != nil {
		return Result{Error: "conversion took too long"}, nil
	}
	if err != nil {
		if ee := (*exec.ExitError)(nil); !errors.As(err, &ee) {
			return Result{}, err
		}
		return Result{Error: "the file contains no video that can be decoded"}, nil
	}
	return finish(out, tmp, dst)
}
