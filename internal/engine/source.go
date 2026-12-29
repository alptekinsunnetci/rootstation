package engine

import (
	"errors"
	"io"
	"log/slog"
	"mime"
	"net"
	"net/http"
	"net/http/httputil"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/stream"
)

// maxAhead is how far a source may run ahead of real time before we stop reading.
const maxAhead = 8 * time.Second

// maxTimeless is how many bytes may claim to contain no audio at all. Limits
// on time and bit rate would not notice them.
const maxTimeless = 1 << 20

// maxKbps is more than any sound format needs.
const maxKbps = 10_000

// allowance limits bytes by the clock, whatever length the sound claims to
// have. A minute's worth may come at once, for example after a stalled line.
type allowance struct {
	left float64
	last time.Time
}

func (a *allowance) take(n, limitKbps int, now time.Time) bool {
	if limitKbps <= 0 || limitKbps > maxKbps {
		limitKbps = maxKbps
	}
	perSecond := float64(limitKbps) * 125 * 1.25
	if a.last.IsZero() {
		a.left = 60 * perSecond
	} else {
		a.left = min(a.left+now.Sub(a.last).Seconds()*perSecond, 60*perSecond)
	}
	a.last = now
	a.left -= float64(n)
	return a.left >= 0
}

// sourceInfo is what an encoder says about its stream.
type sourceInfo struct {
	Name, Genre, Description, URL string
	BitrateKbps                   int
	Started                       time.Time
	UserAgent                     string
}

// codecFor maps a request content type to a codec. Encoders that send none mean MP3.
func codecFor(ct string) (audio.Codec, string, bool) {
	if ct == "" {
		return audio.MP3, "audio/mpeg", true
	}
	t, _, err := mime.ParseMediaType(ct)
	if err != nil {
		t = strings.ToLower(strings.TrimSpace(ct))
	}
	switch t {
	case "audio/mpeg", "audio/mp3", "audio/x-mpeg", "audio/mpeg3":
		return audio.MP3, "audio/mpeg", true
	case "audio/aacp", "audio/x-aacp":
		return audio.AAC, "audio/aacp", true
	case "audio/aac", "audio/x-aac", "audio/aac-adts", "audio/x-hx-aac-adts":
		return audio.AAC, "audio/aac", true
	case "application/ogg", "audio/ogg", "audio/x-ogg", "application/x-ogg", "audio/opus", "audio/vorbis":
		return audio.Ogg, "audio/ogg", true
	case "audio/flac", "audio/x-flac":
		return audio.FLAC, "audio/flac", true
	}
	return 0, "", false
}

func iceHeader(r *http.Request, name, charset string) string {
	for _, p := range []string{"Ice-", "Icy-", "X-Audiocast-"} {
		if v := r.Header.Get(p + name); v != "" {
			return stream.CleanText(stream.DecodeText(v, charset), 256)
		}
	}
	return ""
}

func (e *Engine) handleSource(w *recorder, r *http.Request) {
	w.access.Service = events.ServiceSource
	w.Header().Set("Connection", "close") // audio may follow; never parse it as a request
	m := e.lookup(r.URL.Path)
	if m == nil {
		http.Error(w, "no such mount", http.StatusNotFound)
		return
	}
	w.access.Station, w.access.Mount = m.station.id, m.name
	if e.cfg.Edge {
		http.Error(w, "this server only distributes streams, connect to the main server", http.StatusForbidden)
		return
	}
	if !e.sourceAuth(w, r, m) {
		return
	}
	codec, contentType, ok := codecFor(r.Header.Get("Content-Type"))
	if !ok {
		http.Error(w, "supported are MP3, AAC (ADTS), FLAC, and Ogg with Vorbis, Opus or FLAC", http.StatusUnsupportedMediaType)
		return
	}
	src := &stream.Source{ID: newID(), ContentType: contentType, Started: time.Now()}
	var conn atomic.Pointer[hijacked]
	var kicked atomic.Bool
	src.Kick = func() {
		kicked.Store(true)
		if c := conn.Load(); c != nil {
			c.Close()
		}
	}
	if err := m.Attach(src); err != nil {
		http.Error(w, err.Error(), http.StatusForbidden)
		return
	}
	defer m.Detach(src)

	if !e.track() {
		http.Error(w, "the server is stopping", http.StatusServiceUnavailable)
		return
	}
	defer e.conns.Done()
	c, rd, err := e.hijack(w)
	if err != nil {
		http.Error(w, "cannot take over connection", http.StatusInternalServerError)
		return
	}
	defer c.Close()
	conn.Store(c)
	if kicked.Load() {
		c.Close()
	}
	w.hijacked = true
	acc := *w.access
	e.access.Append(acc)

	expect := strings.EqualFold(r.Header.Get("Expect"), "100-continue")
	reply := "HTTP/1.0 200 OK\r\nServer: " + serverHeader + "\r\n\r\n"
	if expect {
		reply = "HTTP/1.1 100 Continue\r\n\r\n"
	} else if r.ProtoAtLeast(1, 1) {
		reply = "HTTP/1.1 200 OK\r\nServer: " + serverHeader + "\r\nConnection: close\r\n\r\n"
	}
	c.SetWriteDeadline(time.Now().Add(10 * time.Second))
	if _, err := io.WriteString(c, reply); err != nil {
		acc.Reason = "client_gone"
		e.closeAccess(acc)
		return
	}

	var body io.Reader = rd
	if len(r.TransferEncoding) > 0 && r.TransferEncoding[0] == "chunked" {
		body = httputil.NewChunkedReader(rd)
	} else if r.ContentLength > 0 {
		body = io.LimitReader(rd, r.ContentLength)
	}

	charset := m.station.cfg.Load().MetadataCharset
	info := sourceInfo{
		Name: iceHeader(r, "Name", charset), Genre: iceHeader(r, "Genre", charset),
		Description: iceHeader(r, "Description", charset), URL: iceHeader(r, "Url", charset),
		Started: src.Started, UserAgent: stream.CleanText(r.UserAgent(), 128),
	}
	br := iceHeader(r, "Bitrate", charset)
	if br == "" {
		br = iceHeader(r, "Br", charset)
	}
	br, _, _ = strings.Cut(br, ",")
	info.BitrateKbps, _ = strconv.Atoi(strings.TrimSpace(br))
	if info.BitrateKbps < 0 || info.BitrateKbps > 2000 {
		info.BitrateKbps = 0
	}
	m.mu.Lock()
	m.info = info
	m.mu.Unlock()
	m.sourceConnects.Add(1)
	e.metrics.sources.Add(1)
	defer e.metrics.sources.Add(-1)
	log := slog.With("mount", m.path(), "source", src.ID)
	log.Info("source connected", "codec", codec.String(), "agent", info.UserAgent)

	n, reason := int64(0), "internal_error"
	defer func() { // whatever happens, the record of the connection must get its end
		acc.BytesReceived, acc.Reason = n, reason
		e.closeAccess(acc)
		log.Info("source disconnected", "reason", reason, "bytes", n)
	}()
	n, reason = e.readSource(c, body, m, src, codec)
	if kicked.Load() {
		reason = "kicked"
	}
	if reason == "eof" && expect {
		c.SetWriteDeadline(time.Now().Add(time.Second))
		io.WriteString(c, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Length: 0\r\n\r\n")
	}
}

// readSource parses audio until the source ends and returns why it ended.
func (e *Engine) readSource(c net.Conn, body io.Reader, m *mount, src *stream.Source, codec audio.Codec) (total int64, reason string) {
	timeout := e.cfg.SourceTimeout.Duration()
	if codec.InOgg() { // silence can fit into very long pages
		timeout = max(timeout, 30*time.Second)
	}
	parser := audio.NewParser(codec)
	chunker := stream.Chunker{Target: chunkDuration}
	buf := make([]byte, 8<<10)
	lastFrame, clock := time.Now(), time.Now()
	alive := true
	var rateBytes int64
	var rateDur time.Duration
	var allowed allowance
	var timeless int // bytes since the audio last got longer
	push := func(ch *stream.Chunk) {
		if ch == nil || !alive {
			return
		}
		rateBytes += int64(len(ch.Data))
		rateDur += ch.Dur
		clock = clock.Add(ch.Dur)
		alive = m.Push(src, ch)
	}
	for {
		c.SetReadDeadline(time.Now().Add(timeout))
		n, err := body.Read(buf)
		now := time.Now()
		if n > 0 {
			total += int64(n)
			m.bytesIn.Add(int64(n))
			if !allowed.take(n, m.station.cfg.Load().MaxBitrateKbps, now) {
				return total, "bitrate_limit"
			}
			parser.Write(buf[:n], func(f audio.Frame) {
				lastFrame = now
				if timeless += len(f.Data); f.Samples > 0 {
					timeless = 0
				}
				for _, ch := range chunker.Add(f) {
					push(ch)
				}
			})
		}
		switch {
		case !alive:
			return total, "replaced"
		case errors.Is(err, os.ErrDeadlineExceeded):
			push(chunker.Flush())
			return total, "timeout"
		case errors.Is(err, io.EOF):
			push(chunker.Flush())
			return total, "eof"
		case err != nil:
			push(chunker.Flush())
			return total, "connection_lost"
		case now.Sub(lastFrame) > timeout, timeless > maxTimeless:
			return total, "no_valid_audio"
		}
		if rateDur >= 10*time.Second {
			kbps := int(float64(rateBytes) * 8 / 1000 / rateDur.Seconds())
			if limit := m.station.cfg.Load().MaxBitrateKbps; limit > 0 && kbps > limit+limit/10 {
				return total, "bitrate_limit"
			}
			rateBytes, rateDur = 0, 0
		}
		if clock.Before(now) {
			clock = now
		}
		if clock.Sub(now) > maxAhead+time.Minute {
			return total, "no_valid_audio" // a minute in one read is less than 2 kbit/s
		}
		for ahead := clock.Sub(now); ahead > maxAhead && m.Source() == src; ahead -= time.Second {
			time.Sleep(min(ahead-maxAhead, time.Second))
		}
	}
}
