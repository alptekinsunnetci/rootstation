package engine

import (
	"os/exec"
	"strings"
	"testing"
	"time"

	"rootstation.com/broadcast-server/internal/config"
)

// These tests use real encoders and decoders. They are skipped without ffmpeg.
func TestFFmpegEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg not installed")
	}
	for _, c := range []struct{ name, encoder, format, mime, proto string }{
		{"mp3", "libmp3lame", "mp3", "audio/mpeg", "put"},
		{"aac", "aac", "adts", "audio/aac", "put"},
		{"mp3 legacy", "libmp3lame", "mp3", "audio/mpeg", "legacy"},
		{"aac legacy", "aac", "adts", "audio/aacp", "legacy"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s := baseSnapshot()
			s.Stations[0].Mounts[0].Hold, s.Stations[0].Mounts[0].GiveUp = config.Seconds(5), 30
			e := startEngine(t, s, nil)
			args := []string{"-hide_banner", "-loglevel", "error", "-re", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100",
				"-ac", "2", "-c:a", c.encoder, "-b:a", "128k", "-f", c.format, "-content_type", c.mime}
			if c.proto == "legacy" {
				args = append(args, "-legacy_icecast", "1")
			}
			enc := exec.Command("ffmpeg", append(args, "icecast://source:"+testPassword+"@"+e.Addr()+"/radyo1/canli")...)
			var encErr strings.Builder
			enc.Stderr = &encErr
			if err := enc.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() { enc.Process.Kill(); enc.Wait() }()
			waitFor(t, "ffmpeg on air", func() bool { p := e.lookup("/radyo1").Program(); return p != nil && p.Ring.Head() >= 4 })
			const title = "Şebnem Ferah - Sil Baştan (İğüö)"
			if s := metadata(t, e, "mount=/radyo1/canli&mode=updinfo&song="+strings.ReplaceAll(title, " ", "+")); s != 200 {
				t.Fatal(s)
			}
			time.Sleep(5 * time.Second) // let the title pass the start burst
			url := "http://" + e.Addr() + "/radyo1/canli"
			out, err := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "warning", "-xerror", "-err_detect", "explode",
				"-t", "8", "-i", url, "-f", "null", "-").CombinedOutput()
			if err != nil || len(strings.TrimSpace(string(out))) > 0 {
				t.Errorf("decoder: %v\n%s", err, out)
			}
			probe, err := exec.Command("ffprobe", "-hide_banner", "-loglevel", "error", "-show_entries",
				"format_tags=StreamTitle,icy-name:stream=codec_name,sample_rate,channels", "-of", "default=nw=1", url).CombinedOutput()
			if err != nil || !strings.Contains(string(probe), "StreamTitle="+title) || !strings.Contains(string(probe), "codec_name="+c.name[:3]) {
				t.Errorf("probe: %v\n%s", err, probe)
			}
			if encErr.Len() > 0 {
				t.Errorf("encoder: %s", encErr.String())
			}
		})
	}
}
