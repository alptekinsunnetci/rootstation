package av

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

func unhex(t *testing.T, s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestAudioConfig(t *testing.T) {
	for _, c := range []struct {
		hex           string
		object, rate  int
		channels, per int
	}{
		{"1210", 2, 44100, 2, 1024}, {"1190", 2, 48000, 2, 1024}, {"1188", 2, 48000, 1, 1024},
		{"2B11 8800", 5, 24000, 2, 1024}, {"11B0", 2, 48000, 6, 1024}, {"1194", 2, 48000, 2, 960},
	} {
		a, err := ParseAudio(unhex(t, c.hex))
		if err != nil || a.Object != c.object || a.Rate != c.rate || a.Channels != c.channels || a.Samples != c.per {
			t.Errorf("%s: %+v %v", c.hex, a, err)
		}
	}
	for _, bad := range []string{"", "12", "0A10", "1200", "FFFF", "1678"} {
		if a, err := ParseAudio(unhex(t, bad)); err == nil {
			t.Errorf("%s accepted: %+v", bad, a)
		}
	}
}

func TestADTS(t *testing.T) {
	frame := func(n int) []byte {
		size := n + 7
		return append([]byte{0xFF, 0xF1, 0x4C, 0x80 | byte(size>>11), byte(size >> 3), byte(size<<5) | 31, 0xFC}, bytes.Repeat([]byte{7}, n)...)
	}
	b := append(append([]byte{1, 2, 0xFF, 3}, frame(100)...), frame(2000)...)
	a, frames, rest, err := SplitADTS(append(b, frame(50)[:30]...))
	if err != nil || a == nil || a.Rate != 48000 || a.Channels != 2 || len(frames) != 2 || len(frames[1]) != 2000 || len(rest) != 30 {
		t.Fatal(a, len(frames), len(rest), err)
	}
}

func TestDamagedInput(t *testing.T) {
	sps, _ := base64.StdEncoding.DecodeString("Z2QAH6zZQFAFuwFqAgICgAAAAwCAAAAeB4wYyw==")
	pps, _ := base64.StdEncoding.DecodeString("aOvjyyLA")
	v, err := ParseVideo(sps, pps)
	if err != nil || v.Width != 1280 || v.Height != 720 || v.Codec() != "avc1.64001f" {
		t.Fatal(v, err)
	}
	again, size, err := ParseAVCC(v.AVCC())
	if err != nil || size != 4 || !again.Same(v) {
		t.Fatal(size, err)
	}
	// Nothing cut or changed may crash.
	head := v.AVCC()
	for i := range head {
		ParseAVCC(head[:i])
		for _, x := range []byte{0, 1, 0x7F, 0x80, 0xFF} {
			c := bytes.Clone(head)
			c[i] = x
			if w, _, err := ParseAVCC(c); err == nil {
				Header(w, nil)
			}
		}
	}
	var p Picture
	for _, bad := range []string{"000000", "00000005 41", "FFFFFFFF 41"} {
		if p.AddSized(unhex(t, bad), 4) == nil {
			t.Error("accepted", bad)
		}
	}
	if p.AddSized(bytes.Repeat([]byte{0, 0, 0, 1, 0x41}, maxNALs+1), 4) == nil {
		t.Error("a picture of too many parts was accepted")
	}
	p = Picture{}
	if err := p.AddStartCodes(unhex(t, "00000109F0 00000001 0641 000001 65AABB000000 000001 0C")); err != nil || !p.Key || hex.EncodeToString(p.Data) != "0000000206410000000365aabb" {
		t.Error(hex.EncodeToString(p.Data), p.Key, err)
	}
	var tags Tags
	for _, bad := range []string{"", "17", "1700", "17000000", "1701000000", "27", "97 68766331", "12"} {
		tags.Tag(true, 0, unhex(t, bad))
		tags.Tag(false, 0, unhex(t, bad))
	}
	if _, err := tags.Tag(true, 0, unhex(t, "9068766331")); !errors.Is(err, ErrCodec) { // HEVC
		t.Error(err)
	}
}

func TestClock(t *testing.T) {
	var tags Tags
	if a := tags.Time(1000); a != Clock {
		t.Error(a)
	}
	tags.Time(990)
	tags.Time(0x7FFFFFFF)
	tags.Time(0xFFFFFFF0)
	if a, b := tags.Time(0xFFFFFFF0), tags.Time(16); b-a != 32*Clock/1000 {
		t.Error("the clock does not go on after 49 days", a, b)
	}
}

// encode makes a stream with the FLV muxer of ffmpeg, the same tags as RTMP has.
func encode(t *testing.T, seconds int, args ...string) []byte {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	a := []string{"-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "testsrc2=size=640x360:rate=30", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", strconv.Itoa(seconds)}
	a = append(append(a, args...), "-f", "flv", "pipe:1")
	var errOut bytes.Buffer
	cmd := exec.Command("ffmpeg", a...)
	cmd.Stderr = &errOut
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err, errOut.String())
	}
	return b
}

var x264 = []string{"-c:v", "libx264", "-preset", "ultrafast", "-bf", "2", "-g", "60", "-c:a", "aac", "-ar", "48000", "-ac", "2"}

// feed writes an FLV file into l and returns the number of pictures.
func feed(t *testing.T, l *Live, flv []byte, tags *Tags) (pictures int) {
	t.Helper()
	r := bytes.NewReader(flv)
	if err := ReadFLVHead(r); err != nil {
		t.Fatal(err)
	}
	for {
		kind, ms, body, err := ReadTag(r, 8<<20)
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		if kind != 8 && kind != 9 {
			continue
		}
		p, err := tags.Tag(kind == 9, ms, body)
		if err != nil {
			t.Fatal(err)
		}
		if p == nil {
			continue
		}
		if p.Video {
			pictures++
		}
		if err := l.Write(p, tags.Video, tags.Audio, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
}

// probe decodes a file completely and counts what is in it.
func probe(t *testing.T, file string) (pictures, sounds int, seconds float64) {
	t.Helper()
	out, err := exec.Command("ffmpeg", "-hide_banner", "-nostdin", "-loglevel", "warning", "-i", file, "-f", "null", "-").CombinedOutput()
	if err != nil || len(bytes.TrimSpace(out)) > 0 {
		t.Fatalf("the file cannot be decoded without complaints: %v\n%s", err, out)
	}
	out, err = exec.Command("ffprobe", "-v", "error", "-count_frames", "-show_entries", "stream=codec_type,nb_read_frames:format=duration", "-of", "default=nw=1", file).Output()
	if err != nil {
		t.Fatal(err)
	}
	kind := ""
	for l := range strings.Lines(string(out)) {
		k, v, _ := strings.Cut(strings.TrimSpace(l), "=")
		switch k {
		case "codec_type":
			kind = v
		case "nb_read_frames":
			n, _ := strconv.Atoi(v)
			if kind == "video" {
				pictures = n
			} else {
				sounds = n
			}
		case "duration":
			seconds, _ = strconv.ParseFloat(v, 64)
		}
	}
	return
}

func TestLiveFFmpeg(t *testing.T) {
	t.Parallel()
	l := NewLive()
	var file bytes.Buffer
	var segs []*Segment
	l.Finished = func(s *Segment) {
		if len(segs) == 0 {
			file.Write(s.Head.Data)
		}
		segs = append(segs, s)
		for _, p := range s.Parts {
			file.Write(p.Data)
		}
	}
	flv := encode(t, 20, x264...)
	var tags Tags
	want := feed(t, l, flv, &tags)
	st, ok := l.Status()
	if !ok || st.Head.Codecs() == "" || st.KeyEvery != 2 || st.Head.Video.Width != 640 || st.Head.Audio.Rate != 48000 {
		t.Errorf("%+v", st)
	}
	l.Break()
	if len(segs) != 10 {
		t.Fatal(len(segs), "segments")
	}
	for _, s := range segs {
		if s.Dur < 2*Clock-Clock/100 || s.Dur > 2*Clock+Clock/100 || len(s.Parts) < 4 || !s.Parts[0].Key {
			t.Errorf("segment of %d ticks with %d parts", s.Dur, len(s.Parts))
		}
		for _, p := range s.Parts {
			if p.Dur > l.longest || p.Dur < partMin {
				t.Error("a part is longer than announced, or too short:", p.Dur)
			}
		}
	}
	name := filepath.Join(t.TempDir(), "a.mp4")
	os.WriteFile(name, file.Bytes(), 0o600)
	pictures, sounds, sec := probe(t, name)
	if pictures != want || pictures != 600 || sounds < 930 || sounds > 940 {
		t.Error(pictures, want, sounds)
	}
	t.Log("duration", sec)
	// Sound and pictures must begin together.
	out, _ := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=start_time", "-of", "csv=p=0", name).Output()
	var v, a float64
	fmt.Sscanf(strings.ReplaceAll(string(out), "\n", " "), "%f %f", &v, &a)
	if d := v - a; d > 0.1 || d < -0.1 {
		t.Error("sound and pictures are not together:", string(out))
	}

	// The same encoder comes back: a discontinuity, numbers go on.
	last := segs[len(segs)-1].Seq
	tags = Tags{}
	feed(t, l, flv, &tags)
	l.Break()
	if s := segs[10]; s.Seq != last+1 || !s.Disc || s.Head != segs[9].Head {
		t.Error(s.Seq, last, s.Disc)
	}
	// Another picture size needs another header.
	tags = Tags{}
	feed(t, l, encode(t, 4, append([]string{"-vf", "scale=320:180"}, x264...)...), &tags)
	if s := segs[20]; !s.Disc || s.Head == segs[19].Head || s.Head.Video.Width != 320 {
		t.Error("no new header")
	}
}

func TestPlaylistFFmpeg(t *testing.T) {
	t.Parallel()
	l := NewLive()
	if _, ok := l.Playlist(false); ok {
		t.Fatal("a playlist without a stream")
	}
	var tags Tags
	flv := encode(t, 60, x264...)
	feed(t, l, flv, &tags)
	text, ok := l.Playlist(false)
	if !ok || strings.Contains(text, "PART") {
		t.Fatal(text)
	}
	if n := strings.Count(text, "#EXTINF"); n != 12 { // 24 seconds
		t.Error(n, "segments listed")
	}
	low, _ := l.Playlist(true)
	if !strings.Contains(low, "CAN-BLOCK-RELOAD=YES,PART-HOLD-BACK=1.5") || !strings.Contains(low, "#EXT-X-PRELOAD-HINT:TYPE=PART") {
		t.Error(low)
	}
	// Everything listed exists.
	for _, m := range regexp.MustCompile(`(\d+)\.(\d+)\.m4s"(,INDEPENDENT=YES)?\n`).FindAllStringSubmatch(low, -1) {
		seq, _ := strconv.ParseUint(m[1], 10, 64)
		i, _ := strconv.Atoi(m[2])
		if l.Part(seq, i) == nil && !strings.Contains(low, "HINT:TYPE=PART,URI=\""+m[1]+"."+m[2]) {
			t.Error("part is missing", m[0])
		}
	}
	for _, m := range regexp.MustCompile(`(?m)^(\d+)\.m4s$`).FindAllStringSubmatch(low, -1) {
		if seq, _ := strconv.ParseUint(m[1], 10, 64); l.Segment(seq) == nil {
			t.Error("segment is missing", m[0])
		}
	}
	if len(l.segs) != 12+keptMore {
		t.Error(len(l.segs), "segments in memory")
	}
	// Waiting for what comes next.
	cur := l.cur.Seq
	n := len(l.cur.Parts)
	if !l.Wait(nil, cur, n-1) || !l.Wait(nil, cur-1, -1) || l.Wait(nil, cur+5, -1) {
		t.Error("wait")
	}
	stop := make(chan struct{})
	close(stop)
	if l.Wait(stop, cur, n) {
		t.Error("a part that does not exist yet")
	}
	done := make(chan bool)
	go func() { done <- l.Wait(nil, cur, n) }()
	l.Break()
	if !<-done {
		t.Error("nobody was woken")
	}
	gaps := l.gaps
	l.Reset()
	if _, ok := l.Playlist(true); ok || l.gaps != gaps {
		t.Error("the stream is over")
	}
}

// Without a key frame nobody could join, and memory would fill up.
func TestNoKeyFrame(t *testing.T) {
	sps, _ := base64.StdEncoding.DecodeString("Z2QAH6zZQFAFuwFqAgICgAAAAwCAAAAeB4wYyw==")
	pps, _ := base64.StdEncoding.DecodeString("aOvjyyLA")
	v, _ := ParseVideo(sps, pps)
	l := NewLive()
	var err error
	i := int64(0)
	for ; err == nil && i < 10000; i++ {
		err = l.Write(&Packet{Video: true, Key: i == 0, DTS: i * 3000, PTS: i * 3000, Data: []byte{0, 0, 0, 1, 0x41}}, v, nil, time.Now())
	}
	if !errors.Is(err, ErrKeyframes) || i < 590 || i > 610 {
		t.Error(i, err)
	}
	// Times that jump or stand still must not break anything.
	l = NewLive()
	for _, at := range []int64{0, 3000, 3000, 2000, 6000, 200 * Clock, 200*Clock + 3000, 5, 3005, 6005} {
		if err := l.Write(&Packet{Video: true, Key: true, DTS: at, PTS: at, Data: []byte{0, 0, 0, 1, 0x65}}, v, nil, time.Now()); err != nil {
			t.Error(at, err)
		}
	}
	l.Break()
	if len(l.segs) != 3 || !l.segs[1].Disc || !l.segs[2].Disc {
		t.Error(len(l.segs))
	}
}

// Another quality has segments with the same numbers and times, also when it
// comes later, begins in the middle or misses something.
func TestFollowFFmpeg(t *testing.T) {
	t.Parallel()
	main, other := NewLive(), NewLive()
	other.Main = main
	flv := encode(t, 20, x264...)
	for round := range 2 {
		var a, b Tags
		feed(t, main, flv, &a)
		if round == 0 { // it starts too late for the first segments
			b.started, b.last = true, 0
		}
		skip := flv
		if round == 0 {
			r := bytes.NewReader(flv)
			ReadFLVHead(r)
			skip = append([]byte{}, flv[:13]...)
			for {
				kind, ms, body, err := ReadTag(r, 8<<20)
				if err != nil {
					break
				}
				if ms > 3000 || len(body) < 100 && ms == 0 {
					skip = AppendTag(skip, kind == 9, ms, body)
				}
			}
		}
		feed(t, other, skip, &b)
		main.Break()
		other.Break()
	}
	if len(other.segs) == 0 || other.segs[len(other.segs)-1].Seq != main.segs[len(main.segs)-1].Seq {
		t.Fatal(len(other.segs), "segments")
	}
	for _, s := range other.segs {
		m := main.Segment(s.Seq)
		if m == nil {
			continue
		}
		if m.Dur != s.Dur || m.Disc != s.Disc || m.gap != s.gap || !m.Began.Equal(s.Began) || m.Parts[0].Start(m.Head.Audio) != s.Parts[0].Start(s.Head.Audio) || len(m.Parts) != len(s.Parts) {
			t.Errorf("%d: %d %d, %v %v, %d %d", s.Seq, m.Dur, s.Dur, m.Disc, s.Disc, m.gap, s.gap)
		}
	}
	x, _ := main.Playlist(false)
	y, _ := other.Playlist(false)
	if strings.ReplaceAll(x, fmt.Sprint(main.head.ID), "") != strings.ReplaceAll(y, fmt.Sprint(other.head.ID), "") {
		t.Error(x, y)
	}
}

// Jumps of the clock begin new segments without filling the time that is kept.
func TestManyBreaks(t *testing.T) {
	v := &Video{SPS: []byte{0x67, 0x42, 0, 31, 1, 2}, PPS: []byte{0x68, 1, 2}, Width: 640, Height: 360, SARWidth: 1, SARHeight: 1, Profile: 0x42, Level: 31}
	l := NewLive()
	for i := range 2000 {
		at := int64(i%2) * 2 * jump
		for range 2 {
			if err := l.Write(&Packet{Video: true, Key: true, DTS: at, PTS: at, Data: []byte{0, 0, 0, 1, 0x65}}, v, nil, time.Now()); err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(l.segs) > maxSegments || l.Breaks() != 1999 {
		t.Error(len(l.segs), "segments after", l.Breaks(), "breaks")
	}
	// Nobody waits for what is far away.
	last := l.cur.Seq
	for _, x := range []struct {
		seq  uint64
		part int
	}{{last + 3, 0}, {last, 100}, {last + 1, 6}} {
		if l.Wait(make(chan struct{}), x.seq, x.part) {
			t.Error(x)
		}
	}
}

// Players stop for a moment at a very short part at the end of a segment.
func TestPartsAreEven(t *testing.T) {
	v := &Video{SPS: []byte{0x67, 0x42, 0, 31, 1, 2}, PPS: []byte{0x68, 1, 2}, Width: 640, Height: 360, SARWidth: 1, SARHeight: 1, Profile: 0x42, Level: 31}
	for _, x := range []struct {
		fps float64
		key []int // pictures from one key frame to the next, over and over
	}{{30, []int{60}}, {25, []int{50}}, {50, []int{100}}, {60, []int{120}}, {30000.0 / 1001, []int{60}}, {24, []int{48}}, {30, []int{30}}, {30, []int{75}}, {30, []int{100}},
		{25, []int{250}}, {15, []int{30}}, {30, []int{60, 61}}, {30, []int{60, 60, 37, 60, 60, 60, 12, 60}}, {30, []int{60, 7, 60, 60, 60, 51, 60, 60, 60}}, {25, []int{50, 50, 9, 14, 50, 50, 50, 50}}, {5, []int{10}}} {
		l := NewLive()
		n, shortest, longest := 0, int64(Clock), int64(0)
		segs := 0
		l.Finished = func(s *Segment) {
			if segs++; segs < 4 { // the distance of the key frames is not known at first
				return
			}
			for _, p := range s.Parts {
				shortest, longest = min(shortest, p.Dur), max(longest, p.Dur)
			}
		}
		for k := range 60 {
			for i := range x.key[k%len(x.key)] {
				at := int64(float64(n)*1000/x.fps) * Clock / 1000 // RTMP counts milliseconds
				n++
				if err := l.Write(&Packet{Video: true, Key: i == 0, DTS: at, PTS: at, Data: []byte{0, 0, 0, 1, 0x65}}, v, nil, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
		}
		if segs < 10 || shortest < partMin || longest > Clock*7/10 || longest > l.longest || l.target > 11 {
			t.Errorf("%.2f pictures per second, key frames after %v: %d segments, parts from %.3f to %.3f s, announced %.3f s, segments of %d s", x.fps, x.key, segs, float64(shortest)/Clock, float64(longest)/Clock, float64(l.longest)/Clock, l.target)
		}
	}
}
