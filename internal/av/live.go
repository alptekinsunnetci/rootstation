package av

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	segmentMin   = 2 * Clock         // a segment ends at the first key frame after this
	segmentMax   = 20 * Clock        // without a key frame the stream is not usable
	partTarget   = Clock / 2         // low latency: parts of a segment, about
	partMin      = Clock / 4         // hls.js takes a segment for complete when less than 0.2 s is missing, and then waits for the next one
	listedTime   = 24 * Clock        // at least this much is in the playlist
	listedMin    = 6                 // and this many segments
	keptMore     = 4                 // still served to players with an older playlist
	partsFor     = 3                 // the last segments also list their parts
	jump         = 10 * Clock        // a larger step in time is a new beginning
	audioSlack   = Clock / 10        // smaller differences to the clock of the samples are rounding
	maxSegBytes  = 128 << 20         // of one segment
	maxPartItems = 4000              // samples of one part
	maxSegments  = 300               // many more than a stream with a sound clock needs
	maxAhead     = 5                 // parts that a player may ask for before they exist
	besideMin    = 3                 // segments of another quality before it is offered
	besideLate   = 3                 // and how far it may be behind
	cutSlack     = Clock / 500       // times of an encoder are rounded to milliseconds
	startAt      = int64(10 * Clock) // sound may begin a little before the first picture
)

// ErrKeyframes ends a stream that players could not join.
var ErrKeyframes = errors.New("no key frame for 20 seconds; set the keyframe interval of the encoder to 2 seconds")

// Part is a piece of a segment that can be played before the segment is complete.
type Part struct {
	Data []byte
	Dur  int64
	Key  bool // starts with a key frame
}

// Segment is one HLS segment.
type Segment struct {
	Seq   uint64
	Began time.Time
	Dur   int64
	Disc  bool // does not continue the one before
	Head  *Head
	Parts []*Part
	Size  int
	Done  bool

	// Filler is what viewers see while the encoder is gone.
	Filler bool

	from int64  // time of its first picture in the clock of the source
	gap  uint64 // number of discontinuities up to its beginning
}

// cut is a place where a new segment begins. Other qualities of the same
// stream begin theirs there, too, with the same number and time, so that
// players can change between them.
type cut struct {
	seq   uint64
	pts   int64 // of the key frame, in the clock of the source
	shift int64 // from there to the time line of the segments
	disc  bool
	gap   uint64
	began time.Time
}

const keptCuts = 64

// Head is the initialisation segment of all segments with the same format.
type Head struct {
	ID    uint64
	Data  []byte
	Video *Video
	Audio *Audio
}

// Same reports whether the segments of both can follow each other in one file.
func (h *Head) Same(o *Head) bool {
	return h == o || h != nil && o != nil && h.Video.Same(o.Video) && h.Audio.Same(o.Audio)
}

// Codecs is the value for the main playlist.
func (h *Head) Codecs() string {
	s := h.Video.Codec()
	if h.Audio != nil {
		s += "," + h.Audio.Codec()
	}
	return s
}

// Live cuts one stream into segments and keeps the last ones in memory.
type Live struct {
	// Finished is called without a lock for every complete segment.
	Finished func(*Segment)
	// Main is the stream of which this one is another quality, or nil.
	Main *Live
	// Filler marks new segments, see Segment. Only for the writer.
	Filler bool

	mu      sync.Mutex
	segs    []*Segment // complete ones
	cur     *Segment
	head    *Head
	next    uint64 // number of the next segment
	heads   uint64
	gaps    uint64 // discontinuities so far
	cuts    []cut
	frag    uint32
	changed chan struct{} // closed and replaced with every new part
	version uint64
	cache   [2]struct {
		version uint64
		text    string
	}
	target  int   // announced longest segment in seconds, only grows within a stream
	longest int64 // announced longest part

	// Writer side, one goroutine.
	open              bool  // a stream is running
	from              int64 // source time that stands for base
	base              int64 // of this stream in the time line of the segments
	end               int64 // where the time line ends
	wall              time.Time
	video, audio      run
	partFrom, partDur int64
	held              *Packet // its duration is known when the next one comes
	lastDur           int64
	nextSound         int64 // in samples
	keyAt             int64
	keyEvery          int64
	keyGaps           [4]int64 // the last ones; encoders put more key frames between the regular ones when the scene changes
	joined            cut      // of the current segment, in another quality
	broken            bool     // the next segment does not continue the last one
	breaks            int

	pictures int
	seen     []mark
}

type mark struct {
	at       time.Time
	bytes    int
	pictures int
	dur      int64 // by the clock of the encoder
}

// NewLive numbers segments from the clock, so numbers keep growing after a restart.
func NewLive() *Live {
	return &Live{next: uint64(time.Now().Unix()), heads: uint64(time.Now().Unix()), changed: make(chan struct{}), target: 2, longest: partTarget, end: startAt}
}

// Write takes the next packet. Pictures before the first key frame are left out.
func (l *Live) Write(p *Packet, v *Video, a *Audio, now time.Time) error {
	if v == nil {
		return nil
	}
	if l.open && (!v.Same(l.head.Video) || !a.Same(l.head.Audio)) {
		l.Break()
	}
	if l.open {
		at := p.DTS - l.from + l.base
		if at < l.end-jump || at > l.end+jump {
			l.Break()
		}
	}
	if !l.open {
		if !p.Video || !p.Key {
			return nil
		}
		if l.Main != nil {
			c, ok := l.Main.cutAt(p.PTS)
			if !ok {
				return nil
			}
			l.join(c)
		}
		l.begin(p, v, a, now)
	}
	if !p.Video {
		return l.sound(p)
	}
	return l.picture(p)
}

func (l *Live) begin(p *Packet, v *Video, a *Audio, now time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.head == nil || !v.Same(l.head.Video) || !a.Same(l.head.Audio) {
		l.heads++
		l.head = &Head{ID: l.heads, Data: Header(v, a), Video: v, Audio: a}
	}
	l.open, l.from, l.base, l.wall = true, p.DTS, l.end, now
	if l.Main != nil {
		l.base = p.DTS + l.joined.shift
	}
	l.video, l.audio = run{id: videoTrack}, run{id: audioTrack}
	l.held, l.lastDur, l.partDur, l.nextSound, l.keyAt, l.keyEvery = nil, Clock/30, 0, -1, p.DTS, 0
	l.keyGaps = [4]int64{}
	if len(l.segs) == 0 {
		l.target, l.longest = 2, partTarget
	}
	l.start(p)
}

// start opens the segment that begins with the key frame p.
func (l *Live) start(p *Packet) {
	at := p.DTS - l.from
	s := &Segment{Seq: l.next, Began: l.wall.Add(time.Duration(at) * time.Second / Clock), Disc: l.broken, Head: l.head, from: p.DTS, Filler: l.Filler}
	if l.Main != nil {
		s.Seq, s.Began, s.Disc, s.gap = l.joined.seq, l.joined.began, l.joined.disc, l.joined.gap
	} else {
		if s.Disc {
			l.gaps++
		}
		s.gap = l.gaps
		l.cuts = append(l.cuts, cut{s.Seq, p.PTS, l.base - l.from, s.Disc, s.gap, s.Began})
		if len(l.cuts) > keptCuts {
			l.cuts = append([]cut{}, l.cuts[1:]...)
		}
	}
	l.cur = s
	l.next = s.Seq + 1
	l.broken = false
	l.partFrom = at + l.base
}

// cutAt finds the segment that begins with the picture of the given time.
func (l *Live) cutAt(pts int64) (cut, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := len(l.cuts) - 1; i >= 0; i-- {
		if d := l.cuts[i].pts - pts; d > -cutSlack && d < cutSlack {
			return l.cuts[i], true
		}
	}
	return cut{}, false
}

// join prepares the next segment, which begins at a cut of the main stream.
// Numbers in a playlist have no gaps, so older segments may have to go.
func (l *Live) join(c cut) {
	l.joined = c
	l.mu.Lock()
	defer l.mu.Unlock()
	if n := len(l.segs); n > 0 && l.segs[n-1].Seq+1 != c.seq {
		l.segs = nil
		l.notify()
	}
}

func (l *Live) sound(p *Packet) error {
	a := l.head.Audio
	if a == nil {
		return nil
	}
	at := (p.DTS - l.from + l.base) * int64(a.Rate) / Clock
	if at < 0 {
		return nil
	}
	if d := at - l.nextSound; l.nextSound < 0 || d > audioSlack*int64(a.Rate)/Clock {
		l.nextSound = at
		if n := len(l.audio.samples); n > 0 { // the last sound lasts until then
			before := l.audio.base
			for _, x := range l.audio.samples[:n-1] {
				before += int64(x.dur)
			}
			l.audio.samples[n-1].dur = uint32(at - before)
		}
	} else if d < -audioSlack*int64(a.Rate)/Clock {
		return nil // the same time once more
	}
	if len(l.audio.samples) == 0 {
		l.audio.base = l.nextSound
	}
	if len(l.audio.samples) >= maxPartItems {
		return ErrFormat
	}
	l.audio.samples = append(l.audio.samples, sample{data: p.Data, dur: uint32(a.Samples), key: true})
	l.nextSound += int64(a.Samples)
	return nil
}

func (l *Live) picture(p *Packet) error {
	if h := l.held; h != nil {
		if p.DTS <= h.DTS { // no two pictures at the same time
			c := *p
			c.DTS = h.DTS + 1
			p = &c
		}
		l.lastDur = p.DTS - h.DTS
		l.commit(h, l.lastDur)
	}
	at := p.DTS - l.from + l.base
	if p.Key {
		if d := p.DTS - l.keyAt; d > 0 {
			l.mu.Lock()
			l.keyEvery = d
			l.mu.Unlock()
			copy(l.keyGaps[1:], l.keyGaps[:])
			l.keyGaps[0] = d
		}
		l.keyAt = p.DTS
	}
	in := p.DTS - l.cur.from
	split := p.Key && in >= segmentMin && (l.partDur >= partMin || in > 3*segmentMin)
	var c cut
	if l.Main != nil {
		split = false
		if p.Key {
			c, split = l.Main.cutAt(p.PTS)
		}
	}
	switch {
	case split:
		l.flush()
		l.finish()
		if l.Main != nil {
			l.join(c)
		}
		l.mu.Lock()
		l.start(p)
		l.mu.Unlock()
	case p.DTS-l.cur.from > segmentMax || l.cur.Size > maxSegBytes:
		return ErrKeyframes
	case len(l.video.samples) > 0 && l.partDur >= l.partLen(in)-l.lastDur/2 || len(l.video.samples) >= maxPartItems:
		l.flush()
	}
	l.held = p
	l.end = at + l.lastDur
	return nil
}

// partLen is how long the current part should be, so that the parts fill the
// segment evenly. in is the time since the segment began.
func (l *Live) partLen(in int64) int64 {
	end := int64(segmentMin) // where the next segment is expected
	if every := slices.Max(l.keyGaps[:]); every > 0 {
		end = l.keyAt - l.cur.from
		for end < segmentMin || end <= in {
			end += every
		}
	}
	left := end - (in - l.partDur)
	if left <= 0 {
		return partTarget
	}
	n := max((left+partTarget/2)/partTarget, 1)
	if left/n > partTarget*6/5 {
		n++
	}
	return left / n
}

func (l *Live) commit(p *Packet, dur int64) {
	if len(l.video.samples) == 0 {
		l.video.base = p.DTS - l.from + l.base
	}
	l.video.samples = append(l.video.samples, sample{data: p.Data, dur: uint32(dur), offset: int32(p.PTS - p.DTS), key: p.Key})
	l.partDur += dur
}

// flush publishes what has been collected as a part.
func (l *Live) flush() {
	if len(l.video.samples) == 0 {
		return
	}
	l.frag++
	part := &Part{Data: fragment(l.frag, l.video, l.audio), Dur: l.partDur, Key: l.video.samples[0].key}
	n := len(l.video.samples)
	l.video.samples, l.audio.samples, l.partDur = nil, nil, 0
	l.mu.Lock()
	defer l.mu.Unlock()
	l.longest = max(l.longest, part.Dur)
	l.cur.Parts = append(l.cur.Parts, part)
	l.cur.Dur += part.Dur
	l.cur.Size += len(part.Data)
	now := time.Now()
	l.pictures += n
	l.seen = append(l.seen, mark{now, len(part.Data), n, part.Dur})
	for len(l.seen) > 1 && now.Sub(l.seen[0].at) > 10*time.Second {
		l.seen = l.seen[1:]
	}
	l.notify()
}

func (l *Live) notify() {
	l.version++
	close(l.changed)
	l.changed = make(chan struct{})
}

// finish completes the current segment.
func (l *Live) finish() {
	l.mu.Lock()
	s := l.cur
	if l.cur = nil; len(s.Parts) == 0 {
		l.broken = l.broken || s.Disc
		l.mu.Unlock()
		return
	}
	s.Done = true
	l.target = max(l.target, int(math.Round(float64(s.Dur)/Clock)))
	l.segs = append(l.segs, s)
	if l.first() > keptMore || len(l.segs) > maxSegments {
		l.segs = append([]*Segment{}, l.segs[1:]...) // the old list would keep the dropped one in memory
	}
	l.notify()
	l.mu.Unlock()
	if l.Finished != nil {
		l.Finished(s)
	}
}

// first is the index of the first listed segment.
func (l *Live) first() int {
	var d int64
	n := 0
	for i := len(l.segs) - 1; i >= 0; i-- {
		d += l.segs[i].Dur
		if n++; n >= listedMin && d >= max(listedTime, int64(4*l.target)*Clock) {
			return i
		}
	}
	return 0
}

// Break ends the running stream; the next one starts with a discontinuity.
func (l *Live) Break() {
	if !l.open {
		return
	}
	if l.held != nil {
		l.commit(l.held, l.lastDur)
		l.held = nil
	}
	l.flush()
	l.finish()
	l.mu.Lock()
	l.open, l.broken, l.seen = false, true, nil
	l.mu.Unlock()
	l.breaks++
}

// Breaks counts how often a running stream has ended. Only for the writer.
func (l *Live) Breaks() int { return l.breaks }

// Reset forgets everything, because the broadcast is over. Numbers go on.
func (l *Live) Reset() {
	l.Break()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.segs = nil
	l.notify()
}

// Forget drops all segments. Unlike Reset it does not touch the running stream,
// so that any goroutine may call it.
func (l *Live) Forget() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.segs = nil
	l.notify()
}

// Beside reports whether this quality can be played next to the main stream.
func (l *Live) Beside(main *Live) bool {
	m := main.Last()
	l.mu.Lock()
	defer l.mu.Unlock()
	n := len(l.segs)
	return m != nil && n >= besideMin && l.segs[n-1].Seq+besideLate >= m.Seq
}

// Status describes the running stream.
type Status struct {
	Head     *Head
	Kbps     int
	FPS      float64
	KeyEvery float64 // seconds between key frames
}

func (l *Live) Status() (s Status, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if !l.open || l.head == nil {
		return s, false
	}
	s.Head, s.KeyEvery = l.head, float64(l.keyEvery)/Clock
	if n := len(l.seen); n > 1 {
		if d := l.seen[n-1].at.Sub(l.seen[0].at).Seconds(); d > 0.5 {
			bytes, pictures, dur := 0, 0, int64(1)
			for _, m := range l.seen[1:] {
				bytes, pictures, dur = bytes+m.bytes, pictures+m.pictures, dur+m.dur
			}
			s.Kbps, s.FPS = int(float64(bytes)*8/1000/d+0.5), math.Round(float64(pictures)*Clock/float64(dur)*100)/100
		}
	}
	return s, true
}

// Ready reports whether a player could start, and with which format and bit rate.
func (l *Live) Ready() (h *Head, bandwidth int, ok bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.segs) == 0 {
		return nil, 0, false
	}
	for _, s := range l.segs[l.first():] {
		bandwidth = max(bandwidth, int(float64(s.Size)*8*Clock/float64(max(s.Dur, Clock/10))))
	}
	return l.segs[len(l.segs)-1].Head, bandwidth, true
}

// Wait blocks until part number part of segment seq exists; part -1 means the
// whole segment. It reports false when done is closed first or when that is too far ahead.
func (l *Live) Wait(done <-chan struct{}, seq uint64, part int) bool {
	for {
		l.mu.Lock()
		last := l.next // of nothing yet
		if l.cur != nil {
			last = l.cur.Seq
		}
		ok := seq < last || l.cur != nil && seq == last && part >= 0 && part < len(l.cur.Parts)
		ch := l.changed
		next := 0 // part
		if l.cur != nil && seq == last {
			next = len(l.cur.Parts)
		}
		far := seq > last+2 || part > next+maxAhead
		l.mu.Unlock()
		if ok {
			return true
		}
		if far {
			return false
		}
		select {
		case <-ch:
		case <-done:
			return false
		}
	}
}

// WaitSegment blocks until there is a complete segment or done is closed.
func (l *Live) WaitSegment(done <-chan struct{}) {
	for {
		l.mu.Lock()
		n, ch := len(l.segs), l.changed
		l.mu.Unlock()
		if n > 0 {
			return
		}
		select {
		case <-ch:
		case <-done:
			return
		}
	}
}

// Playlist returns the media playlist, with parts for low latency if asked.
// The addresses in it are relative.
func (l *Live) Playlist(low bool) (string, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.segs) == 0 {
		return "", false
	}
	c := &l.cache[0]
	if low {
		c = &l.cache[1]
	}
	if c.version != l.version || c.text == "" {
		c.version, c.text = l.version, l.render(low)
	}
	return c.text, true
}

func seconds(t int64) string { return fmt.Sprintf("%.5f", float64(t)/Clock) }

func (l *Live) render(low bool) string {
	var b strings.Builder
	first := l.first()
	discs := l.segs[first].gap
	if l.segs[first].Disc {
		discs-- // it is counted when its tag is read
	}
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:9\n#EXT-X-TARGETDURATION:%d\n", l.target)
	if low {
		fmt.Fprintf(&b, "#EXT-X-SERVER-CONTROL:CAN-BLOCK-RELOAD=YES,PART-HOLD-BACK=%s\n#EXT-X-PART-INF:PART-TARGET=%s\n", seconds(3*l.longest), seconds(l.longest))
	}
	fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d\n#EXT-X-DISCONTINUITY-SEQUENCE:%d\n#EXT-X-INDEPENDENT-SEGMENTS\n", l.segs[first].Seq, discs)
	list := l.segs[first:]
	if low && l.cur != nil {
		list = append(list[:len(list):len(list)], l.cur)
	}
	var head *Head
	for i, s := range list {
		if s.Disc {
			b.WriteString("#EXT-X-DISCONTINUITY\n")
		}
		if s.Head != head {
			head = s.Head
			fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"init-%d.mp4\"\n", head.ID)
		}
		fmt.Fprintf(&b, "#EXT-X-PROGRAM-DATE-TIME:%s\n", s.Began.UTC().Format("2006-01-02T15:04:05.000Z"))
		if low && i >= len(list)-partsFor {
			for j, p := range s.Parts {
				key := ""
				if p.Key {
					key = ",INDEPENDENT=YES"
				}
				fmt.Fprintf(&b, "#EXT-X-PART:DURATION=%s,URI=\"%d.%d.m4s\"%s\n", seconds(p.Dur), s.Seq, j, key)
			}
		}
		if s.Done {
			fmt.Fprintf(&b, "#EXTINF:%s,\n%d.m4s\n", seconds(s.Dur), s.Seq)
		}
	}
	if low && l.cur != nil {
		fmt.Fprintf(&b, "#EXT-X-PRELOAD-HINT:TYPE=PART,URI=\"%d.%d.m4s\"\n", l.cur.Seq, len(l.cur.Parts))
	}
	return b.String()
}

// Segment returns a complete segment, or nil.
func (l *Live) Segment(seq uint64) *Segment {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, s := range l.segs {
		if s.Seq == seq {
			return s
		}
	}
	return nil
}

// Part returns one part, or nil.
func (l *Live) Part(seq uint64, i int) *Part {
	l.mu.Lock()
	defer l.mu.Unlock()
	list := l.segs
	if l.cur != nil {
		list = append(list[:len(list):len(list)], l.cur)
	}
	for _, s := range list {
		if s.Seq == seq && i >= 0 && i < len(s.Parts) {
			return s.Parts[i]
		}
	}
	return nil
}

// Head returns an initialisation segment that a listed segment still needs.
func (l *Live) Head(id uint64) *Head {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.head != nil && l.head.ID == id {
		return l.head
	}
	for _, s := range l.segs {
		if s.Head.ID == id {
			return s.Head
		}
	}
	return nil
}

// Last returns the newest complete segment, or nil.
func (l *Live) Last() *Segment {
	l.mu.Lock()
	defer l.mu.Unlock()
	if n := len(l.segs); n > 0 {
		return l.segs[n-1]
	}
	return nil
}
