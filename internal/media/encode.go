package media

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Live encoding. The engine connects to a unix socket, sends one JSON line and
// then audio; it gets one JSON line and then the encoded audio. This container
// decodes untrusted input, so it has no access to the engine itself.

// EncodeRequest is the first line from the engine.
type EncodeRequest struct {
	Codec string `json:"codec"`         // of the input
	Out   string `json:"out,omitempty"` // of the output; empty: the same
	Kbps  int    `json:"bitrate_kbps"`
	Name  string `json:"name"` // for the log
}

// EncodeReply is the first line to the engine.
type EncodeReply struct {
	Error string `json:"error,omitempty"`
}

// LiveBitrates are the bit rates a station can add.
var LiveBitrates = []int{48, 64, 96, 128, 192}

// Encoders runs live encoders.
type Encoders struct {
	slot chan struct{}
	// Command is replaced in tests.
	Command func(ctx context.Context, r EncodeRequest) *exec.Cmd
	// Silence is how long an encoder may deliver nothing before it is stopped.
	// The engine gives up earlier when its source is quiet.
	Silence time.Duration
}

func NewEncoders(limit int) *Encoders {
	return &Encoders{slot: make(chan struct{}, max(limit, 1)), Command: ffmpegLive, Silence: 45 * time.Second}
}

func ffmpegLive(ctx context.Context, r EncodeRequest) *exec.Cmd {
	enc, out := "libmp3lame", []string{"-write_xing", "0", "-id3v2_version", "0", "-f", "mp3"}
	probe, filter := "4096", "aresample=async=1"
	if r.Codec != "mp3" {
		enc, out = "aac", []string{"-f", "adts"}
	}
	if r.Out != "" {
		// The headers can be long. Each song may count its time from zero again,
		// so the samples are counted here instead.
		probe, filter = "1048576", "asetpts=N/SR/TB"
		out = append([]string{"-ar", "48000", "-ac", "2"}, out...)
	}
	// async=1 replaces frames that cannot be decoded by silence, so that the
	// output stays exactly as long as the input. For the same reason "nobuffer"
	// must not be used: it drops the frames read while probing. Encoding gives
	// way to the engine.
	// Pictures inside the headers are refused and the memory is limited, see Convert.
	args := []string{"-c", `ulimit -v 1048576; exec nice -n 10 ffmpeg "$@"`, "ffmpeg", "-hide_banner", "-nostdin", "-loglevel", "error", "-protocol_whitelist", "pipe", "-max_pixels", "1",
		"-probesize", probe, "-analyzeduration", "0", "-threads", "1", "-f", r.Codec, "-i", "pipe:0",
		"-map", "0:a:0", "-vn", "-map_metadata", "-1", "-af", filter, "-c:a", enc, "-b:a", strconv.Itoa(r.Kbps) + "k", "-threads", "1", "-flush_packets", "1"}
	return exec.CommandContext(ctx, "sh", append(append(args, out...), "pipe:1")...)
}

// ListenAndServe accepts the engine on a unix socket.
func (e *Encoders) ListenAndServe(path string) error {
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
	return e.Serve(ln)
}

func (e *Encoders) Serve(ln net.Listener) error {
	for {
		c, err := ln.Accept()
		if err != nil {
			return err
		}
		go e.handle(c)
	}
}

func readRequest(rd *bufio.Reader) (r EncodeRequest, err error) {
	line, err := rd.ReadSlice('\n') // at most the size of the buffer
	if err != nil {
		return r, err
	}
	if err := json.Unmarshal(line, &r); err != nil {
		return r, err
	}
	same := r.Out == "" && (r.Codec == "mp3" || r.Codec == "aac")
	other := r.Out == "aac" && (r.Codec == "ogg" || r.Codec == "flac")
	if !same && !other || !slices.Contains(LiveBitrates, r.Kbps) {
		return r, errors.New("unsupported format")
	}
	return r, nil
}

func (e *Encoders) handle(c net.Conn) {
	defer c.Close()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	rd := bufio.NewReaderSize(c, 4096)
	req, err := readRequest(rd)
	if err == nil {
		select {
		case e.slot <- struct{}{}:
			defer func() { <-e.slot }()
		default:
			err = fmt.Errorf("all %d encoders are in use", cap(e.slot))
		}
	}
	var reply EncodeReply
	if err != nil {
		reply.Error = err.Error()
	}
	if werr := json.NewEncoder(c).Encode(reply); werr != nil || err != nil {
		return
	}
	c.SetDeadline(time.Time{}) // the engine closes the connection when it is done

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := e.Command(ctx, req)
	var errOut strings.Builder
	// A process that hangs notices neither the end of its input nor a closed connection.
	hung := time.AfterFunc(e.Silence, func() {
		cancel()
		c.Close() // Run waits for the copying of the input, too
	})
	defer hung.Stop()
	cmd.Stdin, cmd.Stdout, cmd.Stderr = rd, writerFunc(func(b []byte) (int, error) {
		hung.Reset(e.Silence)
		return c.Write(b)
	}), &limited{w: &errOut, n: 2000}
	cmd.WaitDelay = time.Second // do not wait for input that nobody reads any more
	log := slog.With("mount", req.Name, "codec", req.Codec, "bitrate_kbps", req.Kbps)
	log.Info("encoder started")
	start := time.Now()
	err = cmd.Run()
	log.Info("encoder ended", "seconds", int(time.Since(start).Seconds()), "err", err, "output", errOut.String())
}

// writerFunc also hides the file descriptor, which would hand the socket to ffmpeg.
type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }
