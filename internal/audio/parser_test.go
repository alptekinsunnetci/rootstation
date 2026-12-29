package audio

import (
	"bytes"
	"math/rand/v2"
	"testing"
)

func collect(p *Parser, data []byte, step func() int) (out [][]byte) {
	for len(data) > 0 {
		n := min(step(), len(data))
		p.Write(data[:n], func(f Frame) { out = append(out, bytes.Clone(f.Data)) })
		data = data[n:]
	}
	return out
}

func TestParserReassemblesAnySplit(t *testing.T) {
	for _, c := range []Codec{MP3, AAC} {
		var in []byte
		for i := range uint32(300) {
			in = append(in, SynthFrame(c, 128, 7, i)...)
		}
		for _, maxStep := range []int{1, 3, 100, 5000} {
			got := collect(NewParser(c), in, func() int { return 1 + rand.IntN(maxStep) })
			if len(got) != 300 {
				t.Fatalf("%v step %d: got %d frames", c, maxStep, len(got))
			}
			for i, f := range got {
				if _, n, ok := SynthInfo(c, f); !ok || n != uint32(i) {
					t.Fatalf("%v: frame %d reads %d ok=%v", c, i, n, ok)
				}
			}
		}
	}
}

func TestParserStartsMidFrameAndSkipsGarbage(t *testing.T) {
	for _, c := range []Codec{MP3, AAC} {
		var in []byte
		for i := range uint32(20) {
			in = append(in, SynthFrame(c, 128, 1, i)...)
		}
		in = in[100:] // cut into the first frame
		in = append(in, 0xFF, 0xFB, 0xFF, 0xF1, 'x', 'y', 'I', 'D')
		for i := range uint32(20) {
			in = append(in, SynthFrame(c, 128, 1, 100+i)...)
		}
		p := NewParser(c)
		got := collect(p, in, func() int { return 77 })
		if len(got) != 39 {
			t.Fatalf("%v: got %d frames, want 39", c, len(got))
		}
		if p.Discarded() == 0 {
			t.Fatalf("%v: garbage not counted", c)
		}
	}
}

func TestParserSkipsID3AndInfoFrame(t *testing.T) {
	tag := append([]byte{'I', 'D', '3', 4, 0, 0, 0, 0, 1, 0}, bytes.Repeat([]byte{0xFF, 0xFB, 0x90, 0}, 32)...)
	info := SynthFrame(MP3, 128, 0, 0)
	copy(info[36:], "Info")
	in := append(tag, info...)
	for i := range uint32(5) {
		in = append(in, SynthFrame(MP3, 128, 0, i)...)
	}
	if got := collect(NewParser(MP3), in, func() int { return 50 }); len(got) != 5 {
		t.Fatalf("got %d frames, want 5", len(got))
	}
}

func TestMP3HeaderVariants(t *testing.T) {
	cases := []struct {
		b             [4]byte
		size, samples int
		f             Format
	}{
		{[4]byte{0xFF, 0xFB, 0x90, 0x00}, 417, 1152, Format{MP3, 44100, 2, 0}},
		{[4]byte{0xFF, 0xFB, 0x92, 0xC0}, 418, 1152, Format{MP3, 44100, 1, 0}},
		{[4]byte{0xFF, 0xF3, 0x80, 0x00}, 208, 576, Format{MP3, 22050, 2, 0}},
		{[4]byte{0xFF, 0xE3, 0x80, 0x00}, 417, 576, Format{MP3, 11025, 2, 0}},
	}
	for _, c := range cases {
		h, ok := parseMP3(append(c.b[:], make([]byte, 6)...))
		if !ok || h.size != c.size || h.samples != c.samples || h.format != c.f {
			t.Errorf("%x: %+v ok=%v", c.b, h, ok)
		}
	}
	for _, bad := range [][4]byte{{0xFF, 0xFD, 0x90, 0}, {0xFF, 0xFB, 0xF0, 0}, {0xFF, 0xFB, 0x00, 0}, {0xFF, 0xFB, 0x9C, 0}} {
		if _, ok := parseMP3(append(bad[:], make([]byte, 6)...)); ok {
			t.Errorf("%x accepted", bad)
		}
	}
}

func FuzzParser(f *testing.F) {
	f.Add([]byte("ID3\x04\x00\x00\x00\x00\x00\x05hello"), true)
	f.Add(append(SynthFrame(MP3, 128, 1, 1), SynthFrame(MP3, 128, 1, 2)...), false)
	f.Fuzz(func(t *testing.T, b []byte, aac bool) {
		c := MP3
		if aac {
			c = AAC
		}
		p := NewParser(c)
		for i := 0; i < len(b); i += 13 {
			p.Write(b[i:min(i+13, len(b))], func(fr Frame) {
				if len(fr.Data) == 0 || fr.Samples <= 0 || fr.Format.SampleRate <= 0 {
					t.Fatal("invalid frame")
				}
			})
		}
		if len(p.splitter.(*frameParser).buf) > 2*8192 {
			t.Fatalf("buffer grew to %d", len(p.splitter.(*frameParser).buf))
		}
	})
}
