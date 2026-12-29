package audio

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"os/exec"
	"slices"
	"testing"
	"time"
)

func TestOggPagesAndChainedStreams(t *testing.T) {
	var in []byte
	in = append(in, "junk OggS more junk"...)
	in = append(in, OggPage(9, 0, 0, true, []byte("fishead\x00"))...) // a stream of another kind
	for s := range uint32(3) {
		in = append(in, SynthOpusHead(100+s, "Song "+string(rune('A'+s)))...)
		for n := range uint32(20) {
			in = append(in, SynthOpusPage(100+s, uint16(s), n)...)
			in = append(in, OggPage(9, n, 0, false, []byte("other"))...)
		}
	}
	for _, step := range []int{1, 7, 500, 10000} {
		p := NewParser(Ogg)
		var heads []*Head
		pages := 0
		for data := in; len(data) > 0; {
			n := min(1+rand.IntN(step), len(data))
			p.Write(data[:n], func(f Frame) {
				if len(heads) == 0 || heads[len(heads)-1] != f.Head {
					heads = append(heads, f.Head)
				}
				if f.Samples != 4800 || f.Format != (Format{Codec: Opus, SampleRate: 48000, Channels: 2}) {
					t.Fatalf("page %d: %d samples, %+v", pages, f.Samples, f.Format)
				}
				if want := SynthOpusPage(100+uint32(pages/20), uint16(pages/20), uint32(pages%20)); !bytes.Equal(want, f.Data) {
					t.Fatalf("page %d differs", pages)
				}
				pages++
			})
			data = data[n:]
		}
		if pages != 60 || len(heads) != 3 {
			t.Fatalf("step %d: %d pages, %d streams", step, pages, len(heads))
		}
		for i, h := range heads {
			if title := "Song " + string(rune('A'+i)); h.Title != title || !bytes.Equal(h.Data, SynthOpusHead(100+uint32(i), title)) {
				t.Fatalf("stream %d: %q", i, h.Title)
			}
		}
	}
}

func TestOggRefusesBrokenAndHugeInput(t *testing.T) {
	page := SynthOpusPage(1, 0, 0)
	for i := range page {
		if i > 60 && i%50 > 0 {
			continue
		}
		p := NewParser(Ogg)
		bad := bytes.Clone(page)
		bad[i] ^= 0x10
		p.Write(SynthOpusHead(1, "x"), func(Frame) { t.Fatal("headers passed on as audio") })
		p.Write(append(bad, make([]byte, 100<<10)...), func(Frame) { t.Fatalf("damaged byte %d not noticed", i) })
	}
	// Headers without end must not fill the memory.
	p := &oggParser{}
	p.WriteAt(OggPage(1, 0, 0, true, []byte("OpusHead\x01\x02\x00\x00\x80\xbb\x00\x00\x00\x00\x00")), nil)
	big := OggPage(1, 1, 0, false, make([]byte, 255*255))
	for range 100 {
		p.WriteAt(big, func(Frame, int64) { t.Fatal("no audio here") })
	}
	if cap(p.pages)+cap(p.packet)+cap(p.buf) > 4*maxHead {
		t.Fatalf("holds %d bytes", cap(p.pages)+cap(p.packet)+cap(p.buf))
	}
}

func TestReserial(t *testing.T) {
	b := append(SynthOpusPage(1, 0, 0), SynthOpusPage(1, 0, 1)...)
	Reserial(b, 77)
	if want := append(SynthOpusPage(77, 0, 0), SynthOpusPage(77, 0, 1)...); !bytes.Equal(b, want) {
		t.Fatal("pages differ")
	}
	Reserial(b[:len(b)-1], 1) // a cut page must not crash
}

// encodeTest makes 5 s of noise with ffmpeg.
func encodeTest(t *testing.T, args ...string) []byte {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("no ffmpeg")
	}
	all := append([]string{"-loglevel", "error", "-f", "lavfi", "-i", "anoisesrc=d=5:c=pink:r=44100,aformat=channel_layouts=stereo",
		"-metadata", "artist=Barış Manço", "-metadata", "title=Dönence"}, args...)
	b, err := exec.Command("ffmpeg", append(all, "pipe:1")...).Output()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestRealStreams(t *testing.T) {
	for _, c := range []struct {
		codec Codec
		want  Format
		args  []string
	}{
		{Ogg, Format{Vorbis, 44100, 2, 0}, []string{"-c:a", "libvorbis", "-f", "ogg"}},
		{Ogg, Format{Opus, 48000, 2, 0}, []string{"-c:a", "libopus", "-f", "ogg"}},
		{Ogg, Format{OggFLAC, 44100, 2, 0}, []string{"-c:a", "flac", "-sample_fmt", "s16", "-f", "ogg"}},
		{FLAC, Format{FLAC, 44100, 2, 16}, []string{"-c:a", "flac", "-sample_fmt", "s16", "-f", "flac"}},
		{FLAC, Format{FLAC, 96000, 2, 24}, []string{"-c:a", "flac", "-ar", "96000", "-sample_fmt", "s32", "-bits_per_raw_sample", "24", "-f", "flac"}},
	} {
		in := encodeTest(t, c.args...)
		var all [][]byte
		for _, step := range []int{1, 1000, 100000} {
			p := NewParser(c.codec)
			var got [][]byte
			samples := 0
			var head *Head
			for data := range slices.Chunk(in, step) {
				p.Write(data, func(f Frame) {
					if f.Format != c.want {
						t.Fatalf("%v: %+v", c.want.Codec, f.Format)
					}
					got, samples, head = append(got, bytes.Clone(f.Data)), samples+f.Samples, f.Head
				})
			}
			if d := Duration(samples, c.want.SampleRate).Seconds(); d < 4.8 || d > 5.1 || head == nil || head.Title != "Barış Manço - Dönence" || p.Discarded() > 0 {
				t.Fatalf("%v: %.2f s, %d bytes discarded, head %+v", c.want.Codec, d, p.Discarded(), head)
			}
			if all != nil && !slices.EqualFunc(all, got, bytes.Equal) {
				t.Fatalf("%v: the result depends on the size of the pieces", c.want.Codec)
			}
			all = got
		}
	}
}

// 512 KB of this took 12 seconds when each byte was checked again.
func TestOggCraftedChecksums(t *testing.T) {
	in := bytes.Repeat([]byte("OggS\x00\xff\xff"), 2<<20/7)
	p, start := NewParser(Ogg), time.Now()
	for len(in) > 0 {
		n := min(len(in), 8192)
		p.Write(in[:n], func(Frame) { t.Fatal("frame") })
		in = in[n:]
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatal("2 MB took", d)
	}
}

func TestOggFLACShortPacket(t *testing.T) {
	body := append([]byte("\x7fFLAC\x01\x00\x00\x01fLaC\x80\x00\x00\x22"), make([]byte, 34)...)
	binary.BigEndian.PutUint32(body[13+4+10:], 44100<<12|1<<9|15<<4)
	page := OggPage(7, 0, 0, true, body)
	n := len(page) - len(body)
	page = append(append(append([]byte{}, page[:26]...), 2, 5, byte(len(body)-5)), page[n:]...)
	binary.LittleEndian.PutUint32(page[22:], pageCRC(page))
	NewParser(Ogg).Write(page, func(Frame) { t.Fatal("frame") })
}

func FuzzParsers(f *testing.F) {
	flac := append(flacHead(Format{FLAC, 44100, 2, 16}), 0xFF, 0xF8, 0xC9, 0x18, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0)
	f.Add(flac)
	f.Add(append(SynthOpusHead(1, "a"), SynthOpusPage(1, 0, 0)...))
	f.Add(OggPage(1, 0, 0, true, append([]byte("\x7fFLAC\x01\x00\x00\x01"), flac[:42]...)))
	f.Add(OggPage(1, 0, 0, true, append([]byte("\x01vorbis\x00\x00\x00\x00\x02\x44\xac\x00\x00"), make([]byte, 14)...)))
	f.Fuzz(func(t *testing.T, b []byte) {
		for _, c := range []Codec{MP3, AAC, Ogg, FLAC} {
			whole := 0
			NewParser(c).Write(b, func(f Frame) {
				if len(f.Data) == 0 || !f.Format.valid() || f.Samples < 0 || (c == Ogg || c == FLAC) && f.Head == nil {
					t.Fatalf("%v: bad frame %+v", c, f)
				}
				whole += len(f.Data)
			})
			split := 0
			p := NewParser(c)
			for x := range slices.Chunk(b, 3) {
				p.Write(x, func(f Frame) { split += len(f.Data) })
			}
			if whole != split {
				t.Fatalf("%v: %d bytes at once, %d in pieces", c, whole, split)
			}
		}
	})
}
