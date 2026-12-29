package video

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/av"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/realtime"
	"rootstation.com/broadcast-server/internal/rtmp"
	"rootstation.com/broadcast-server/internal/srt"
	"rootstation.com/broadcast-server/internal/stream"
	"rootstation.com/broadcast-server/internal/videolink"
)

// States of a station.
const (
	Idle   = "idle"
	Live   = "live"
	Hold   = "hold"        // the encoder is gone, viewers wait for it
	Backup = "backup_file" // and see the backup video meanwhile
)

const (
	introTime   = 10 * time.Second // to show the stream key
	quietEnd    = 12 * time.Second // after a proper end viewers only see the rest
	soundWait   = time.Second      // for the format of the sound, before pictures start without it
	maxPending  = 2000             // packets that wait meanwhile
	maxEncoders = 200              // connections that have not shown a key
	maxFromOne  = 10               // of them from one address
)

type station struct {
	id   string
	s    *Service
	cfg  atomic.Pointer[config.Station]
	live *av.Live

	mu      sync.Mutex
	src     *source
	idle    time.Time // when viewers are told that the stream is over; zero: it runs or is over
	problem *problem
	recProb *problem
	removed bool

	viewers  int // guarded by viewers.mu
	peak     int
	minPeak  int
	bytesOut atomic.Int64
	bytesIn  atomic.Int64

	watching  int // recordings, guarded by viewers.mu
	rec       *recorder
	recording atomic.Bool

	ladder  ladder    // smaller qualities
	others  targets   // other platforms
	instant instant   // viewers by WebRTC
	fillAt  time.Time // when the backup video begins; guarded by mu

	posterAt time.Time // only for tick
	drawing  atomic.Bool
	picture  atomic.Pointer[[]byte]
}

// problem is the last reason why an encoder was refused or cut off. The panel
// explains the codes.
type problem struct {
	At   time.Time `json:"at"`
	Code string    `json:"code"`
}

// source is a connected encoder.
type source struct {
	id      string
	conn    io.Closer
	filler  bool // not an encoder but the backup video
	started time.Time
	encoder string
	secure  bool
	via     string
	srt     *srt.Conn              // nil for other protocols
	reason  atomic.Pointer[string] // set when somebody ended it
	done    chan struct{}
	running atomic.Bool // pictures have arrived
}

func (s *Service) newStation(c *config.Station) *station {
	st := &station{id: c.ID, s: s, live: av.NewLive()}
	st.cfg.Store(c)
	st.rec = newRecorder(st)
	st.live.Finished = st.rec.add
	st.ladder.st, st.others.st = st, st
	st.instant = instant{st: st, stream: realtime.NewStream(c.ID)}
	return st
}

func (st *station) note(code string) {
	st.mu.Lock()
	st.problem = &problem{time.Now().UTC().Truncate(time.Second), code}
	st.mu.Unlock()
}

// recordProblem remembers why recording does not work; empty: it does.
func (st *station) recordProblem(code string) {
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.recProb = nil; code != "" {
		st.recProb = &problem{time.Now().UTC().Truncate(time.Second), code}
	}
}

func (src *source) kick(reason string) {
	src.reason.CompareAndSwap(nil, &reason)
	src.conn.Close()
}

func (st *station) kick(reason string) bool {
	st.mu.Lock()
	src := st.src
	st.mu.Unlock()
	if src == nil {
		return false
	}
	src.kick(reason)
	return true
}

// kickVia only disconnects an encoder that uses this protocol.
func (st *station) kickVia(protocol, reason string) {
	st.mu.Lock()
	src := st.src
	st.mu.Unlock()
	if src != nil && src.via == protocol {
		src.kick(reason)
	}
}

func (st *station) remove() {
	st.mu.Lock()
	st.removed = true
	src := st.src
	st.mu.Unlock()
	if src != nil {
		src.kick("station_removed")
		<-src.done
	}
	st.live.Reset()
	st.ladder.reset()
	st.others.reset()
	st.instant.stream.End()
	st.rec.close()
	st.s.endViewers(st, "station_removed")
}

// attach makes src the source. An encoder that is still connected is replaced:
// usually it is the same one after its line broke.
func (st *station) attach(src *source) bool {
	for {
		st.mu.Lock()
		if st.removed || st.s.closing.Load() {
			st.mu.Unlock()
			return false
		}
		old := st.src
		if old == nil {
			st.src, st.idle, st.fillAt = src, time.Time{}, time.Time{}
			st.mu.Unlock()
			return true
		}
		st.mu.Unlock()
		old.kick("replaced")
		<-old.done
	}
}

func (st *station) detach(src *source, wait time.Duration) {
	st.live.Break()
	st.ladder.stop()
	st.instant.stop()
	st.mu.Lock()
	st.src, st.idle = nil, time.Now().Add(wait)
	st.mu.Unlock()
	close(src.done)
}

func (st *station) tick(now time.Time) {
	st.mu.Lock()
	over := st.src == nil && !st.idle.IsZero() && now.After(st.idle)
	var last *source
	if over { // an encoder that comes just now has to wait until everything is tidy
		st.idle = time.Time{}
		last = &source{conn: closer(func() {}), done: make(chan struct{})}
		st.src = last
	}
	fill := st.src == nil && !st.fillAt.IsZero() && now.After(st.fillAt)
	if fill {
		st.fillAt = time.Time{}
	}
	st.mu.Unlock()
	if fill && !over {
		st.s.work.Go(st.fill)
	}
	st.poster(now)
	if over {
		st.live.Reset()
		st.ladder.reset()
		st.others.reset()
		st.instant.stream.End()
		st.rec.add(nil)
		st.picture.Store(nil)
		st.mu.Lock()
		st.src = nil
		st.mu.Unlock()
		close(last.done)
		slog.Info("the video stream is over", "station", st.id)
	}
}

func (st *station) state() (state string, src *source) {
	st.mu.Lock()
	defer st.mu.Unlock()
	switch {
	case st.src != nil && st.src.filler:
		return Backup, nil
	case st.src != nil && st.src.running.Load():
		return Live, st.src
	case !st.idle.IsZero() || st.src != nil:
		return Hold, st.src
	}
	return Idle, nil
}

// acceptEncoders takes RTMP connections from the engine.
func (s *Service) acceptEncoders(ln net.Listener) {
	var wait lobby
	for {
		c, err := ln.Accept()
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			time.Sleep(10 * time.Millisecond)
			continue
		}
		g := wait.enter(c)
		s.work.Go(func() { s.handleEncoder(c, &wait, g) })
	}
}

// lobby holds the connections that have not shown a stream key. When it is
// full the oldest one has to go: a real encoder needs less than a second.
type lobby struct {
	mu   sync.Mutex
	list []*guest // the oldest first
	from map[netip.Prefix]int
}

type guest struct {
	c    net.Conn
	addr netip.Prefix // once it is known
}

func (l *lobby) enter(c net.Conn) *guest {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.list) >= maxEncoders {
		l.list[0].c.Close()
		l.remove(l.list[0])
	}
	g := &guest{c: c}
	l.list = append(l.list, g)
	return g
}

// is notes where the connection comes from. It reports false when too many
// from there are waiting.
func (l *lobby) is(g *guest, a netip.Addr) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	k := auth.Key(a)
	if !slices.Contains(l.list, g) || l.from[k] >= maxFromOne {
		return false
	}
	if l.from == nil {
		l.from = map[netip.Prefix]int{}
	}
	g.addr = k
	l.from[k]++
	return true
}

func (l *lobby) leave(g *guest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.remove(g)
}

func (l *lobby) remove(g *guest) {
	i := slices.Index(l.list, g)
	if i < 0 {
		return
	}
	l.list = slices.Delete(l.list, i, i+1)
	if g.addr.IsValid() {
		if l.from[g.addr]--; l.from[g.addr] <= 0 {
			delete(l.from, g.addr)
		}
	}
}

// splitKey takes the stream key apart: the station, "_" and its password. Ids
// of stations never contain "_".
func splitKey(k string) (id, password string) {
	k, _, _ = strings.Cut(k, "?")
	id, password, _ = strings.Cut(strings.Trim(k, "/ "), "_")
	return strings.ToLower(id), password
}

// encoderName leaves out what many programs write around their name.
func encoderName(s string) string {
	s = stream.CleanText(s, 128)
	if x, ok := strings.CutPrefix(s, "FMLE/3.0 (compatible; "); ok {
		s = strings.TrimSuffix(x, ")")
	}
	return s
}

func (s *Service) handleEncoder(raw net.Conn, wait *lobby, g *guest) {
	defer raw.Close()
	defer wait.leave(g)
	raw.SetDeadline(time.Now().Add(introTime))
	c, err := videolink.ReadHello(raw)
	if err != nil || !wait.is(g, c.Client.Addr()) {
		return
	}
	a := events.Access{ServerID: s.cfg.ServerID, ID: newID(), Phase: "open", Service: events.ServiceSource, Method: "RTMP",
		SrcIP: c.Client.Addr().Unmap().String(), SrcPort: c.Client.Port(), DstIP: c.Server.Addr().Unmap().String(), DstPort: c.Server.Port(), Start: time.Now().UTC()}
	if c.Secure {
		a.Method = "RTMPS"
	}
	p, err := rtmp.Accept(c)
	if err != nil {
		return // a scanner, or a broken line: nothing was exchanged
	}
	id, password := splitKey(p.Name)
	a.URL = "/" + appName(p.App)
	st, hash, code, text := s.checkKey(c, id, password)
	if code != "" {
		p.Refuse(text)
		a.Status, a.Reason = 401, code
		if st != nil {
			a.Station, a.Mount = st.id, Mount
			st.note(code)
		}
		s.logRefused(a)
		return
	}
	wait.leave(g)
	a.Station, a.Mount = st.id, Mount
	raw.SetDeadline(time.Time{})
	src := &source{id: newID(), conn: raw, started: time.Now(), encoder: encoderName(p.Encoder), secure: c.Secure, via: "rtmp", done: make(chan struct{})}
	if !st.attach(src) {
		p.Refuse("The station is not active.")
		return
	}
	if st.cfg.Load().SourcePasswordHash != hash { // changed just now, before this encoder could be found
		src.kick("new_key")
	}
	s.serveEncoder(st, src, a, p.Received, func() string {
		raw.SetWriteDeadline(time.Now().Add(introTime))
		if p.Allow() != nil {
			return "client_gone"
		}
		return st.receive(raw, p, src)
	})
}

// serveEncoder keeps the records of an encoder that is attached. receive reads
// the stream until it ends and returns why.
func (s *Service) serveEncoder(st *station, src *source, a events.Access, received func() int64, receive func() string) {
	a.Account, a.Status = st.id+"/source", 200
	s.access.Append(a)
	s.metrics.sources.Add(1)
	log := slog.With("station", st.id, "source", src.id)
	log.Info("video encoder connected", "encoder", src.encoder, "protocol", src.via, "encrypted", src.secure)
	reason := "client_gone"
	defer func() {
		if r := src.reason.Load(); r != nil {
			reason = *r
		}
		wait, fill := s.cfg.Hold, time.Time{}
		switch reason {
		case "eof":
			wait = min(wait, quietEnd)
		case "shutdown", "new_key", "station_removed":
		case "client_gone", "timeout", "replaced", "kicked":
			fill = time.Now().Add(min(fillAfter, wait/2))
		default:
			fill = time.Now().Add(min(fillAfter, wait/2))
			st.note(reason)
		}
		if st.cfg.Load().Video.Backup != "" {
			st.mu.Lock()
			st.fillAt = fill
			st.mu.Unlock()
		}
		st.detach(src, wait)
		s.metrics.sources.Add(-1)
		a.Phase, a.End, a.BytesReceived, a.Reason = "close", time.Now().UTC(), received(), reason
		s.access.Append(a)
		log.Info("video encoder disconnected", "reason", reason, "bytes", received())
	}()
	reason = receive()
}

// checkKey finds the station of a stream key. code is empty when it is right.
// hash is the one that it was compared with.
func (s *Service) checkKey(c *videolink.Conn, id, password string) (st *station, hash, code, text string) {
	st, code, text = s.checkEncoder(c.Client.Addr(), id, func(c *config.Station) (bool, error) {
		if hash = c.SourcePasswordHash; password == "" || hash == "" {
			return false, nil
		}
		return s.verifier.Verify(hash, password)
	})
	return
}

// appName is the first part of the address that an encoder names. The rest may
// be the stream key, if somebody has put it into the wrong field.
func appName(s string) string {
	if i := strings.IndexAny(s, "/?&_"); i >= 0 {
		s = s[:i]
	}
	return stream.CleanText(s, 60)
}

func (s *Service) checkEncoder(client netip.Addr, id string, check func(*config.Station) (bool, error)) (st *station, code, text string) {
	if st = s.station(id); st == nil {
		id = "?" // a stranger may invent any number of long names, and each would be remembered
	}
	try, err := s.guard.Load().Begin(client, id)
	if err == nil {
		right := false
		if st != nil {
			right, err = check(st.cfg.Load())
		}
		switch {
		case err != nil:
			try.Cancel()
		case right:
			try.Passed()
			if st.cfg.Load().NoNewListeners {
				return st, "quota", "The traffic of this month is used up."
			}
			return st, "", ""
		default:
			try.Failed()
			s.metrics.authFailures.Add(1)
			return st, "wrong_key", "The stream key is wrong. Copy it again from the panel."
		}
	}
	if errors.Is(err, auth.ErrBlocked) {
		return st, "blocked", "Too many attempts with a wrong stream key. Try again in some minutes."
	}
	return st, "busy", "The server is busy. Try again."
}

// budget limits the bit rate of an encoder. Ten seconds may come at once.
type budget struct {
	left float64
	last time.Time
}

func (b *budget) take(n, kbps int, now time.Time) bool {
	if kbps <= 0 || kbps > config.MaxVideoKbps {
		kbps = config.MaxVideoKbps
	}
	perSecond := float64(kbps) * 125 * 1.2 // the encoder's figure is an average, and there is sound
	if b.last.IsZero() {
		b.left = 10 * perSecond
	} else {
		b.left = min(b.left+now.Sub(b.last).Seconds()*perSecond, 10*perSecond)
	}
	b.last = now
	b.left -= float64(n)
	return b.left >= 0
}

// input puts packets of any protocol into the live stream.
type input struct {
	st      *station
	src     *source
	pending []*av.Packet // until the format of the sound is known
	since   time.Time

	breaks int // of the live stream so far
	jumps  []time.Time
}

// An encoder whose clock jumps now and then only makes viewers see a gap. One
// that jumps all the time would make a new segment and new jobs with every jump.
const (
	maxJumps = 5
	jumpTime = 10 * time.Second
)

var errJumps = errors.New("the times of the stream jump all the time")

func (in *input) steady(now time.Time) bool {
	if n := in.st.live.Breaks(); n != in.breaks {
		in.breaks = n
		in.jumps = append(in.jumps, now)
		if len(in.jumps) > maxJumps {
			old := in.jumps[0]
			in.jumps = in.jumps[1:]
			return now.Sub(old) > jumpTime
		}
	}
	return true
}

func (in *input) write(p *av.Packet, v *av.Video, a *av.Audio, now time.Time) error {
	if !in.src.running.Load() {
		if len(in.pending) == 0 && !(p.Video && p.Key) {
			return nil
		}
		if a == nil {
			if len(in.pending) == 0 {
				in.since = now
			}
			if in.pending = append(in.pending, p); now.Sub(in.since) < soundWait && len(in.pending) < maxPending {
				return nil
			}
		} else {
			in.pending = append(in.pending, p)
		}
		in.src.running.Store(true)
		list := in.pending
		in.pending = nil
		in.st.live.Filler = in.src.filler
		for _, p := range list {
			if err := in.pass(p, v, a, now); err != nil {
				return err
			}
		}
		return nil
	}
	return in.pass(p, v, a, now)
}

func (in *input) pass(p *av.Packet, v *av.Video, a *av.Audio, now time.Time) error {
	if err := in.st.live.Write(p, v, a, now); err != nil {
		return err
	}
	if !in.steady(now) {
		return errJumps
	}
	in.st.ladder.feed(p, v, a, now)
	in.st.others.feed(p, v, a)
	in.st.instant.feed(p, v, a)
	return nil
}

// meter counts what comes in and compares it with the limit.
type meter struct {
	st      *station
	before  int64
	allowed budget
}

func (m *meter) note(received int64, now time.Time) bool {
	n := received - m.before
	if n <= 0 {
		return true
	}
	m.before = received
	m.st.bytesIn.Add(n)
	m.st.s.metrics.bytesIn.Add(n)
	return m.allowed.take(int(n), m.st.cfg.Load().MaxBitrateKbps, now)
}

func streamProblem(err error) string {
	switch {
	case errors.Is(err, av.ErrCodec):
		return "codec"
	case errors.Is(err, av.ErrKeyframes):
		return "keyframes"
	case errors.Is(err, errJumps):
		return "jumps"
	}
	return "damaged"
}

// receive reads the stream until it ends and returns why.
func (st *station) receive(c net.Conn, p *rtmp.Publisher, src *source) string {
	var tags av.Tags
	in := input{st: st, src: src, breaks: st.live.Breaks()}
	last := time.Now() // of a picture
	count := meter{st: st, before: p.Received()}
	for {
		c.SetReadDeadline(time.Now().Add(st.s.cfg.SourceTimeout))
		m, err := p.Read()
		now := time.Now()
		if !count.note(p.Received(), now) {
			return "bitrate"
		}
		switch {
		case errors.Is(err, io.EOF):
			return "eof"
		case errors.Is(err, os.ErrDeadlineExceeded):
			return "timeout"
		case errors.Is(err, rtmp.ErrProtocol):
			return "damaged"
		case err != nil:
			return "client_gone"
		}
		pkt, err := tags.Tag(m.Type == rtmp.TypeVideo, m.Time, m.Body)
		if err == nil && pkt != nil && (tags.Video != nil || pkt.Video) {
			if pkt.Video {
				last = now
			}
			err = in.write(pkt, tags.Video, tags.Audio, now)
		}
		switch {
		case err != nil:
			return streamProblem(err)
		case now.Sub(last) > 3*st.s.cfg.SourceTimeout:
			return "no_pictures"
		}
	}
}
