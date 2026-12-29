//go:build linux

package transcode

import (
	"bufio"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Server runs ffmpeg for the video service.
type Server struct {
	jobs     chan struct{}
	pictures chan struct{}
	sounds   chan struct{}
	silence  time.Duration // without output an encoder is stopped
}

// NewServer allows so many streams at the same time.
func NewServer(streams int) *Server {
	return &Server{jobs: make(chan struct{}, max(streams, 1)), pictures: make(chan struct{}, 2), sounds: make(chan struct{}, 100), silence: 30 * time.Second}
}

func (s *Server) ListenAndServe(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	ln, err := net.Listen("unix", path)
	if err != nil {
		return err
	}
	if err := os.Chmod(path, 0o660); err != nil {
		return err
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go s.handle(c.(*net.UnixConn))
	}
}

func (s *Server) handle(c *net.UnixConn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(greeting))
	rd := bufio.NewReaderSize(c, maxBlock)
	line, err := rd.ReadSlice('\n')
	var q Request
	if err == nil {
		if err = json.Unmarshal(line, &q); err == nil {
			err = q.check()
		}
	}
	if err == nil && len(q.Outputs) > 0 {
		select {
		case s.jobs <- struct{}{}:
			defer func() { <-s.jobs }()
		default:
			err = fmt.Errorf("all %d places are taken", cap(s.jobs))
		}
	} else if err == nil && q.Opus {
		select {
		case s.sounds <- struct{}{}:
			defer func() { <-s.sounds }()
		default:
			err = errors.New("busy")
		}
	} else if err == nil {
		select {
		case s.pictures <- struct{}{}:
			defer func() { <-s.pictures }()
		case <-time.After(greeting / 2):
			err = errors.New("busy")
		}
	}
	var a reply
	if err != nil {
		a.Error = err.Error()
	}
	if werr := json.NewEncoder(c).Encode(a); werr != nil || err != nil {
		return
	}
	c.SetDeadline(time.Time{})
	if q.Opus {
		s.run(c, rd, &q, opusArgs, 0)
		return
	}
	if q.Picture > 0 {
		c.SetDeadline(time.Now().Add(15 * time.Second))
		s.run(c, rd, &q, pictureArgs(q.Picture), 0)
		c.CloseWrite()
		io.Copy(io.Discard, rd) // closing with unread input would discard the picture
		return
	}
	s.run(c, rd, &q, streamArgs(q.Outputs), len(q.Outputs))
}

// Every program reads only from its input, and the memory is limited.
var common = []string{"-hide_banner", "-nostdin", "-loglevel", "error", "-protocol_whitelist", "pipe", "-max_pixels", "9000000", "-threads", "2", "-probesize", "2000000"}

// opusArgs fill gaps in the sound, so that its samples tell the time.
var opusArgs = append(append([]string{}, common...), "-analyzeduration", "0", "-fflags", "nobuffer", "-f", "flv", "-i", "pipe:0", "-map", "0:a:0", "-vn", "-af", "aresample=48000:async=1000", "-ac", "2",
	"-c:a", "libopus", "-b:a", "128k", "-frame_duration", "20", "-f", "ogg", "-page_duration", "20000", "-flush_packets", "1", "pipe:1")

func pictureArgs(width int) []string {
	return append(append([]string{}, common...), "-f", "mp4", "-i", "pipe:0", "-an", "-frames:v", "1", "-vf", fmt.Sprintf("scale=%d:-2", width), "-q:v", "5", "-f", "mjpeg", "pipe:1")
}

// streamArgs keeps the times and the key frames of the source, so that all
// qualities can be cut at the same places.
func streamArgs(outputs []Output) []string {
	var filter strings.Builder
	from := "0:v:0"
	for i, o := range outputs { // each from the one before: less to scale
		fmt.Fprintf(&filter, "[%s]scale=-2:%d,format=yuv420p", from, o.Height)
		if i < len(outputs)-1 {
			fmt.Fprintf(&filter, ",split=2[v%d][w%d];", i, i)
		} else {
			fmt.Fprintf(&filter, "[v%d]", i)
		}
		from = fmt.Sprintf("w%d", i)
	}
	a := append(append([]string{}, common...), "-copyts", "-f", "flv", "-i", "pipe:0", "-filter_complex", filter.String())
	for i, o := range outputs {
		k := strconv.Itoa(o.Kbps)
		a = append(a, "-map", fmt.Sprintf("[v%d]", i), "-map", "0:a:0?", "-c:a", "copy", "-c:v", "libx264", "-preset", "veryfast", "-threads", "4",
			"-b:v", k+"k", "-maxrate", strconv.Itoa(o.Kbps*11/10)+"k", "-bufsize", strconv.Itoa(o.Kbps*3/2)+"k", "-bf", "0", "-g", "1200", "-sc_threshold", "0", "-rc-lookahead", "10",
			"-force_key_frames", "source", "-forced-idr", "1", "-fps_mode", "passthrough", "-max_muxing_queue_size", "4096",
			"-flush_packets", "1", "-flvflags", "no_duration_filesize", "-f", "flv", "pipe:"+strconv.Itoa(3+i))
	}
	return a
}

// run connects ffmpeg with the client until one of them ends.
func (s *Server) run(c *net.UnixConn, rd io.Reader, q *Request, args []string, outputs int) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", `ulimit -v 6291456; exec nice -n "$NICE" ffmpeg "$@"`, "ffmpeg"}, args...)...)
	cmd.Env = append(os.Environ(), "NICE=10")
	if q.Opus { // little work, but at once
		cmd.Env = append(os.Environ(), "NICE=0")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var errOut strings.Builder
	cmd.Stderr = &limited{w: &errOut, n: 2000}
	stop := func() {
		cancel()
		c.Close() // the copying of the input ends, too
	}
	hung := time.AfterFunc(s.silence, stop)
	defer hung.Stop()
	cmd.Stdin = struct{ io.Reader }{rd}
	var readers []*os.File
	if outputs == 0 {
		cmd.Stdout = heard{c, func() { hung.Reset(s.silence) }}
	}
	for range outputs {
		r, w, err := os.Pipe()
		if err != nil {
			slog.Error("transcoder", "err", err)
			return
		}
		defer r.Close()
		defer w.Close()
		readers = append(readers, r)
		cmd.ExtraFiles = append(cmd.ExtraFiles, w)
	}
	start := time.Now()
	if err := cmd.Start(); err != nil {
		slog.Error("transcoder", "err", err)
		return
	}
	for _, w := range cmd.ExtraFiles {
		w.Close()
	}
	var mu sync.Mutex
	var work sync.WaitGroup
	for i, r := range readers {
		work.Go(func() {
			b := make([]byte, 5+maxBlock)
			for {
				n, err := r.Read(b[5:])
				if n > 0 {
					hung.Reset(s.silence)
					b[0] = byte(i)
					binary.BigEndian.PutUint32(b[1:], uint32(n))
					mu.Lock()
					_, werr := c.Write(b[:5+n])
					mu.Unlock()
					if werr != nil {
						stop()
						return
					}
				}
				if err != nil {
					return
				}
			}
		})
	}
	work.Wait()
	err := cmd.Wait()
	if outputs > 0 || err != nil {
		slog.Info("transcoder ended", "stream", q.Name, "outputs", len(q.Outputs), "seconds", int(time.Since(start).Seconds()), "err", err, "output", errOut.String())
	}
}

// heard notes that something has come.
type heard struct {
	w    io.Writer
	note func()
}

func (h heard) Write(b []byte) (int, error) { h.note(); return h.w.Write(b) }

type limited struct {
	w io.Writer
	n int
}

func (l *limited) Write(b []byte) (int, error) {
	if k := min(len(b), l.n); k > 0 {
		l.w.Write(b[:k])
		l.n -= k
	}
	return len(b), nil
}
