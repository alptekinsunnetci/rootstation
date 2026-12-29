package media

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestConvertVideo(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	dir := t.TempDir()
	os.Mkdir(filepath.Join(dir, "uploads"), 0o755)
	os.Mkdir(filepath.Join(dir, "fallback"), 0o755)
	up := func(name string) string { return filepath.Join(dir, "uploads", name) }
	for name, args := range map[string][]string{
		"sound": {"-f", "lavfi", "-i", "testsrc2=size=640x480:rate=25", "-f", "lavfi", "-i", "sine", "-t", "3", "-f", "matroska"},
		"mute":  {"-f", "lavfi", "-i", "testsrc2=size=360x640:rate=60", "-t", "3", "-f", "matroska"},
		"still": {"-f", "lavfi", "-i", "testsrc2=size=1920x1080", "-frames:v", "1", "-f", "image2", "-c:v", "png"},
	} {
		if out, err := exec.Command("ffmpeg", append(append([]string{"-v", "error"}, args...), up(name))...).CombinedOutput(); err != nil {
			t.Fatal(name, string(out))
		}
	}
	os.WriteFile(up("text"), []byte("#EXTM3U\n#EXTINF:1,\nfile:///etc/passwd\n"), 0o600)
	s := New(dir, 1)
	for name, want := range map[string]float64{"sound": 3, "mute": 3, "still": stillSeconds} {
		r, err := s.Convert(t.Context(), Job{Source: name, Target: name + ".flv", Codec: CodecVideo})
		if err != nil || r.Error != "" || r.Seconds < want-0.2 || r.Seconds > want+0.2 {
			t.Error(name, r, err)
			continue
		}
		out, _ := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_name,width,height,r_frame_rate", "-of", "csv=p=0", filepath.Join(dir, "fallback", name+".flv")).CombinedOutput()
		if s := string(out); !strings.Contains(s, "h264,1280,720,30/1") || !strings.Contains(s, "aac") {
			t.Error(name, s)
		}
	}
	if r, err := s.Convert(t.Context(), Job{Source: "text", Target: "x.flv", Codec: CodecVideo}); err != nil || r.Error == "" {
		t.Error(r, err)
	}
}
