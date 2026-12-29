package media

import (
	"bufio"
	"bytes"
	"compress/zlib"
	"context"
	"encoding/binary"
	"hash/crc32"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// A process that neither reads nor writes must not keep its place.
func TestHungEncoderIsStopped(t *testing.T) {
	e := NewEncoders(1)
	e.Silence = 200 * time.Millisecond
	e.Command = func(ctx context.Context, _ EncodeRequest) *exec.Cmd { return exec.CommandContext(ctx, "sleep", "60") }
	a, b := net.Pipe()
	defer a.Close()
	done := make(chan struct{})
	go func() { e.handle(b); close(done) }()
	io.WriteString(a, `{"codec":"mp3","bitrate_kbps":48}`+"\n")
	bufio.NewReader(a).ReadString('\n')
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("still running")
	}
	if len(e.slot) != 0 {
		t.Fatal("slot not given back")
	}
}

// The cover of the file has 16000 x 16000 pixels, 2 GB when decoded.
func TestConvertRefusesHugeCover(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "uploads"), 0o755)
	os.Mkdir(filepath.Join(dir, "fallback"), 0o755)
	const side = 16000
	var idat bytes.Buffer
	z, _ := zlib.NewWriterLevel(&idat, 9)
	rows := make([]byte, 100*(1+side*8))
	z.Write(rows)
	z.Flush()
	n := idat.Len()
	z.Write(rows)
	z.Flush()
	// All zeros, so the second block can be repeated without compressing 2 GB.
	block := bytes.Clone(idat.Bytes()[n:])
	for range side/100 - 2 {
		idat.Write(block)
	}
	z.Close()
	png := []byte("\x89PNG\r\n\x1a\n")
	chunk := func(kind string, data []byte) {
		body := append([]byte(kind), data...)
		png = binary.BigEndian.AppendUint32(png, uint32(len(data)))
		png = append(png, body...)
		png = binary.BigEndian.AppendUint32(png, crc32.ChecksumIEEE(body))
	}
	chunk("IHDR", append(binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(nil, side), side), 16, 6, 0, 0, 0))
	chunk("IDAT", idat.Bytes())
	chunk("IEND", nil)
	size := func(n int) []byte {
		return []byte{byte(n >> 21 & 127), byte(n >> 14 & 127), byte(n >> 7 & 127), byte(n & 127)}
	}
	picture := append([]byte("\x00image/png\x00\x03\x00"), png...)
	frame := append(append([]byte("APIC"), size(len(picture))...), 0, 0)
	frame = append(frame, picture...)
	file := append(append([]byte("ID3\x04\x00\x00"), size(len(frame))...), frame...)
	tone, err := exec.Command("ffmpeg", "-loglevel", "error", "-f", "lavfi", "-i", "sine=duration=3", "-f", "mp3", "pipe:1").Output()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "uploads", "a"), append(file, tone...), 0o644); err != nil {
		t.Fatal(err)
	}
	r, err := New(dir, 1).Convert(t.Context(), Job{Source: "a", Target: "b", Codec: "mp3", SampleRate: 44100, Channels: 2, Bitrate: 128})
	if err != nil || r.Error != "" || r.Seconds < 2.9 {
		t.Fatal(r, err)
	}
	var u syscall.Rusage // Maxrss is the largest child so far, in KB
	if syscall.Getrusage(syscall.RUSAGE_CHILDREN, &u); u.Maxrss > 500<<10 {
		t.Fatalf("ffmpeg used %d MB", u.Maxrss>>10)
	}
}

func TestEncoderRequests(t *testing.T) {
	e := NewEncoders(1)
	e.Command = func(ctx context.Context, _ EncodeRequest) *exec.Cmd { return exec.CommandContext(ctx, "cat") }
	path := filepath.Join(t.TempDir(), "s")
	go e.ListenAndServe(path)
	ask := func(line string) (net.Conn, string) {
		var c net.Conn
		var err error
		for range 100 {
			if c, err = net.Dial("unix", path); err == nil {
				break
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err != nil {
			t.Fatal(err)
		}
		c.SetDeadline(time.Now().Add(8 * time.Second))
		io.WriteString(c, line)
		s, _ := bufio.NewReader(c).ReadString('\n')
		return c, strings.TrimSpace(s)
	}
	for _, bad := range []string{"{}\n", "x\n", `{"codec":"mp3","bitrate_kbps":47}` + "\n", `{"codec":"mp3; rm","bitrate_kbps":48}` + "\n", strings.Repeat("a", 5000)} {
		c, reply := ask(bad)
		if !strings.Contains(reply, "error") {
			t.Errorf("%.20q: %q", bad, reply)
		}
		c.Close()
	}
	good := `{"codec":"mp3","bitrate_kbps":48}` + "\n"
	c, reply := ask(good)
	if reply != "{}" {
		t.Fatal(reply)
	}
	io.WriteString(c, "sound")
	b := make([]byte, 5)
	if _, err := io.ReadFull(c, b); err != nil || string(b) != "sound" {
		t.Fatal(err, string(b))
	}
	c2, reply := ask(good)
	if !strings.Contains(reply, "in use") {
		t.Fatal("limit ignored:", reply)
	}
	c2.Close()
	c.Close()
	for end := time.Now().Add(5 * time.Second); len(e.slot) > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("slot not given back")
		}
	}
}
