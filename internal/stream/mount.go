package stream

import (
	"crypto/rand"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
)

// State tells what a mount is currently playing.
type State int32

const (
	Idle        State = iota // no audio, listeners are refused
	Live                     // the mount's own source
	Hold                     // source lost, waiting for it to return
	BackupMount              // relaying the backup mount
	BackupFile               // looping the backup file
)

func (s State) String() string {
	return [...]string{"idle", "live", "hold", "backup_mount", "backup_file"}[s]
}

// Reasons a Program ends.
const (
	EndSourceLost   = "source_ended"
	EndFormatChange = "format_change"
	EndRemoved      = "mount_removed"
)

var ErrMountInUse = errors.New("mount already has a source")

// Options are the per-mount settings that can change while on air.
type Options struct {
	Hold       time.Duration // silence before a backup starts
	GiveUp     time.Duration // silence before listeners are closed when no backup exists
	Stall      time.Duration // a source this quiet counts as lost
	Burst      time.Duration // audio a new listener gets at once
	Buffer     time.Duration // audio kept in memory; the most a listener may lag
	ChunkDur   time.Duration
	Backup     *Mount
	File       *File
	FileTitle  string
	HLS        *HLS // nil when HLS is off
	OnStateLog func(from, to State)
}

func (o *Options) setDefaults() {
	def := func(d *time.Duration, v time.Duration) {
		if *d <= 0 {
			*d = v
		}
	}
	def(&o.Hold, 5*time.Second)
	def(&o.GiveUp, 30*time.Second)
	def(&o.Stall, time.Second)
	def(&o.Burst, 4*time.Second)
	def(&o.Buffer, 20*time.Second)
	def(&o.ChunkDur, 500*time.Millisecond)
}

// Program is what listeners are attached to. It lives as long as the format
// stays the same; sources come and go behind it without listeners noticing.
type Program struct {
	ID          string
	Format      audio.Format
	ContentType string
	Ring        *Ring
	Done        chan struct{}
	reason      string
}

// Reason is valid after Done is closed.
func (p *Program) Reason() string { return p.reason }

// Source is one connected feeder: an encoder or another engine.
type Source struct {
	ID          string
	ContentType string
	Started     time.Time
	Kick        func() // closes the connection
	last        atomic.Int64
}

func (s *Source) touch()               { s.last.Store(time.Now().UnixNano()) }
func (s *Source) quiet() time.Duration { return time.Since(time.Unix(0, s.last.Load())) }

// Mount is one public stream address.
type Mount struct {
	Name string

	mu          sync.Mutex
	opts        Options
	prog        atomic.Pointer[Program]
	state       atomic.Int32
	src         *Source
	origin      string // who produced the last chunk
	head        *audio.Head
	lossAt      time.Time
	lastPublish time.Time
	lastDur     time.Duration // of the last chunk
	closed      bool

	title     atomic.Pointer[Title] // title of the live source
	fileTitle *Title
	backup    *Program // backup mount's program while relaying
	backupSeq uint64
	fileIdx   int
	fileClock time.Time

	poke chan struct{}
	stop chan struct{}
}

func NewMount(name string, o Options) *Mount {
	o.setDefaults()
	m := &Mount{Name: name, opts: o, lossAt: time.Now(), poke: make(chan struct{}, 1), stop: make(chan struct{})}
	m.title.Store(NewTitle("", ""))
	m.fileTitle = NewTitle(o.FileTitle, "")
	go m.supervise()
	return m
}

func (m *Mount) State() State      { return State(m.state.Load()) }
func (m *Mount) Program() *Program { return m.prog.Load() }

// Options returns the current settings.
func (m *Mount) Options() Options {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.opts
}

// SetOptions applies new settings without interrupting the stream.
func (m *Mount) SetOptions(o Options) {
	o.setDefaults()
	m.mu.Lock()
	if o.File != m.opts.File {
		m.fileIdx = 0
	}
	if o.FileTitle != m.opts.FileTitle {
		m.fileTitle = NewTitle(o.FileTitle, "")
	}
	if o.HLS != nil && o.HLS != m.opts.HLS {
		o.HLS.Reset() // what it has is from before HLS was switched off
	}
	m.opts = o
	m.mu.Unlock()
	m.wakeSupervisor()
}

func (m *Mount) wakeSupervisor() {
	select {
	case m.poke <- struct{}{}:
	default:
	}
}

// Close ends the program and stops the supervisor.
func (m *Mount) Close() {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return
	}
	m.closed = true
	close(m.stop)
	if m.src != nil {
		m.src.Kick()
		m.src = nil
	}
	m.endProgram(EndRemoved)
}

// SetTitle changes the song information of the live source.
func (m *Mount) SetTitle(t *Title) { m.title.Store(t) }

// Title is what listeners currently see.
func (m *Mount) Title() *Title {
	if p := m.Program(); p != nil {
		if h := p.Ring.Head(); h > 0 {
			if c, _ := p.Ring.Get(h - 1); c != nil {
				return c.Title
			}
		}
	}
	return m.title.Load()
}

// Attach makes s the live source. A source that has gone quiet is replaced,
// so an encoder can reconnect before the old connection times out.
func (m *Mount) Attach(s *Source) error {
	s.touch()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return errors.New("mount removed")
	}
	if m.src != nil {
		if m.src.quiet() < 3*time.Second {
			return ErrMountInUse
		}
		m.src.Kick()
	}
	if m.prog.Load() == nil {
		m.title.Store(NewTitle("", ""))
	}
	m.src = s
	return nil
}

// Detach removes s. Listeners stay and the backup steps begin.
func (m *Mount) Detach(s *Source) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.src != s {
		return
	}
	m.src = nil
	if m.State() == Live {
		m.setState(Hold)
		m.lossAt = m.lastPublish
	}
	m.wakeSupervisor()
}

// Source returns the attached live source, or nil.
func (m *Mount) Source() *Source {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.src
}

// Push publishes live audio from s. It reports false when s is no longer the source.
func (m *Mount) Push(s *Source, c *Chunk) bool {
	s.touch()
	c.Title = m.title.Load()
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.src != s {
		return false
	}
	if c.Head != m.head { // Ogg names the song at the start of each stream
		if m.head = c.Head; c.Head != nil && c.Head.Title != "" {
			m.title.Store(NewTitle(c.Head.Title, ""))
			c.Title = m.title.Load()
		}
	}
	if p := m.prog.Load(); p == nil || p.Format != c.Format {
		if p != nil {
			m.endProgram(EndFormatChange)
		}
		m.startProgram(c.Format, s.ContentType)
	}
	if m.State() != Live {
		m.setState(Live)
		m.wakeSupervisor() // it may be parked while the mount is idle
	}
	m.publish(c, s.ID)
	return true
}

func (m *Mount) setState(s State) {
	old := State(m.state.Swap(int32(s)))
	if old != s && m.opts.OnStateLog != nil {
		m.opts.OnStateLog(old, s)
	}
}

func (m *Mount) startProgram(f audio.Format, contentType string) {
	if contentType == "" {
		contentType = f.Codec.ContentType()
	}
	m.origin = ""
	m.prog.Store(&Program{
		ID:          rand.Text(),
		Format:      f,
		ContentType: contentType,
		Ring:        NewRing(int(m.opts.Buffer/m.opts.ChunkDur) + 2),
		Done:        make(chan struct{}),
	})
}

func (m *Mount) endProgram(reason string) {
	if p := m.prog.Load(); p != nil {
		m.prog.Store(nil)
		p.reason = reason
		close(p.Done)
		if reason != EndFormatChange && m.opts.HLS != nil {
			m.opts.HLS.Reset() // or the next broadcast would begin with the end of this one
		}
	}
	m.backup = nil
	m.setState(Idle)
}

func (m *Mount) publish(c *Chunk, origin string) {
	c.Disc = c.Disc || m.origin != "" && m.origin != origin
	m.origin = origin
	m.lastPublish, m.lastDur = time.Now(), c.Dur
	if m.opts.HLS != nil && c.Format.Codec.HLS() { // others are encoded for HLS
		m.opts.HLS.Add(c) // first, it completes the chunk
	}
	m.prog.Load().Ring.Publish(c)
}

// supervise drives everything that happens while the live source is silent.
func (m *Mount) supervise() {
	t := time.NewTimer(0)
	defer t.Stop()
	for {
		select {
		case <-m.stop:
			return
		case <-m.poke:
		case <-t.C:
		}
		t.Reset(m.tick(time.Now()))
	}
}

const tickActive = 100 * time.Millisecond

// tick runs one step and returns the time until the next one.
func (m *Mount) tick(now time.Time) time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return time.Hour
	}
	if m.State() == Live {
		// An Ogg page can last longer than the usual chunk; then the next one is not late.
		stall := m.opts.Stall + min(max(m.lastDur-m.opts.ChunkDur, 0), 10*time.Second)
		if quiet := now.Sub(m.lastPublish); quiet < stall {
			return stall - quiet + time.Millisecond
		}
		m.setState(Hold)
		m.lossAt = m.lastPublish
	}
	if m.opts.Backup == nil && m.opts.File == nil && m.prog.Load() == nil {
		return time.Minute // SetOptions wakes us
	}
	if now.Sub(m.lossAt) < m.opts.Hold {
		return tickActive
	}
	if m.relayBackup(now) || m.playFile(now) {
		return tickActive
	}
	if m.prog.Load() == nil {
		return time.Second
	}
	m.setState(Hold)
	if now.Sub(m.lastPublish) >= m.opts.GiveUp {
		m.endProgram(EndSourceLost)
	}
	return tickActive
}

// relayBackup copies chunk references from the backup mount while that one has a live source.
func (m *Mount) relayBackup(now time.Time) bool {
	b := m.opts.Backup
	if b == nil || b == m || b.State() != Live {
		return false
	}
	bp := b.Program()
	if bp == nil {
		return false
	}
	if p := m.prog.Load(); p == nil {
		m.startProgram(bp.Format, bp.ContentType)
	} else if p.Format != bp.Format {
		return false
	}
	if m.State() != BackupMount || m.backup != bp {
		m.backup = bp
		m.backupSeq = bp.Ring.StartSeq(m.refill(now))
		m.setState(BackupMount)
	}
	for {
		c, lagged := bp.Ring.Get(m.backupSeq)
		if lagged {
			m.backupSeq = bp.Ring.StartSeq(m.opts.Burst)
			continue
		}
		if c == nil {
			return true
		}
		m.backupSeq++
		m.publish(&Chunk{Data: c.Data, Dur: c.Dur, Format: c.Format, Head: c.Head, Title: c.Title}, "mount:"+b.Name)
	}
}

// playFile loops the backup file in real time.
func (m *Mount) playFile(now time.Time) bool {
	f := m.opts.File
	if f == nil {
		return false
	}
	if p := m.prog.Load(); p == nil {
		m.startProgram(f.Format, "")
	} else if p.Format != f.Format {
		return false
	}
	if m.State() != BackupFile {
		m.fileIdx = 0
		m.fileClock = now.Add(-m.refill(now))
		m.setState(BackupFile)
	}
	if now.Sub(m.fileClock) > m.opts.Buffer { // the host was suspended
		m.fileClock = now
	}
	for m.fileClock.Before(now) {
		c, err := f.chunk(m.fileIdx)
		if err != nil {
			slog.Error("backup file unreadable, disabled", "mount", m.Name, "file", f.Path, "err", err)
			m.opts.File = nil
			return false
		}
		m.fileIdx++
		m.fileClock = m.fileClock.Add(c.Dur)
		c.Title = m.fileTitle
		m.publish(c, "file")
	}
	return true
}

// refill is how much audio a backup sends at once, to give listeners back the
// buffer they played out during the silence.
func (m *Mount) refill(now time.Time) time.Duration {
	if m.lastPublish.IsZero() {
		return m.opts.Burst
	}
	return min(now.Sub(m.lastPublish), m.opts.Burst)
}
