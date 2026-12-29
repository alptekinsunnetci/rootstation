// Package config defines the engine's two configuration files: the static
// engine.json and the station snapshot that can be replaced while running.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/cluster"
	"rootstation.com/broadcast-server/internal/media"
	"rootstation.com/broadcast-server/internal/stream"
)

// Seconds is a duration written as a number of seconds.
type Seconds float64

func (s Seconds) Duration() time.Duration { return time.Duration(float64(s) * float64(time.Second)) }

// Engine is read once at start.
type Engine struct {
	ServerID        string   `json:"server_id"`
	Hostname        string   `json:"hostname"`
	Listen          []string `json:"listen"`
	Internal        string   `json:"internal_listen"`
	InternalSocket  string   `json:"internal_socket"`
	DataDir         string   `json:"data_dir"`
	StationsFile    string   `json:"stations_file"`
	FallbackDir     string   `json:"fallback_dir"`
	GeoDir          string   `json:"geo_dir"`        // MaxMind databases, delivered by the panel
	EncoderSocket   string   `json:"encoder_socket"` // media service; empty: no extra HLS qualities
	TrustedProxies  []string `json:"trusted_proxies"`
	ProxyProtocol   []string `json:"proxy_protocol"` // address ranges of TCP proxies that send the PROXY protocol, version 1
	SendBufferBytes int      `json:"send_buffer_bytes"`
	WriteTimeout    Seconds  `json:"write_timeout_seconds"`
	SourceTimeout   Seconds  `json:"source_timeout_seconds"`
	MaxConnections  int      `json:"max_connections"`
	MaxPerAddress   int      `json:"max_connections_per_address"` // default: a tenth of max_connections
	SpoolMaxBytes   int64    `json:"spool_max_bytes"`             // per event file folder
	SourceURL       string   `json:"source_code_url"`
	TLS             TLSPorts `json:"tls"`
	PanelUpstream   string   `json:"panel_upstream"` // loopback address of the panel

	// The video service, see package videolink. Set by the environment, because
	// an engine of an older version would refuse a file that contains them.
	VideoDir   string   `json:"-"` // folder with its sockets; empty: not installed
	RTMPListen []string `json:"-"` // opened while there are video stations
	SRTListen  []string `json:"-"` // likewise, UDP

	// Edge servers relay the streams of the main server.
	Edge           bool     `json:"edge"`
	ClusterListen  []string `json:"cluster_listen"`  // for other servers; the main server opens it when it has edges
	ClusterAddress string   `json:"cluster_address"` // host:port under which the panel reaches this edge

	proxies []netip.Prefix
	Senders []netip.Prefix `json:"-"` // parsed ProxyProtocol
}

// TLSPorts is the static part of the HTTPS setup. The certificate itself is
// ordered for the domains in the snapshot, or read from files if they are given.
type TLSPorts struct {
	Listen     []string `json:"listen"`      // HTTPS, usually ":443"
	HTTPListen []string `json:"http_listen"` // ACME challenge and redirect, usually ":80"
	CertFile   string   `json:"cert_file"`
	KeyFile    string   `json:"key_file"`
	CA         string   `json:"acme_directory"` // empty: Let's Encrypt
	CARootFile string   `json:"acme_root_file"` // only for private or test CAs
}

func (e *Engine) Trusted(a netip.Addr) bool {
	for _, p := range e.proxies {
		if p.Contains(a.Unmap()) {
			return true
		}
	}
	return false
}

// Snapshot is the replaceable part of the configuration.
type Snapshot struct {
	Limits   Limits  `json:"limits"`
	TLS      TLS     `json:"tls"`
	Blocks   []Block `json:"blocks,omitempty"`
	Cluster  Cluster `json:"cluster,omitzero"`
	HomePage string  `json:"home_page,omitempty"` // HTML shown at / of the stream domain
	// Directory lists the public pages of all stations at /stations.
	Directory bool      `json:"directory,omitempty"`
	Stations  []Station `json:"stations"`
}

// MaxHomePage is the largest home page in bytes.
const MaxHomePage = 256 << 10

// Cluster connects a main server and its edges.
type Cluster struct {
	HLSKey string `json:"hls_key,omitempty"` // 64 hex digits; the same on all servers, so sessions can move

	// On the main server.
	Edges      []Edge `json:"edges,omitempty"`
	MainServes bool   `json:"main_serves,omitempty"` // the main server takes its share of the listeners

	// On an edge server.
	Origin *cluster.Peer `json:"origin,omitempty"`
}

// Edge is a server that listeners are sent to.
type Edge struct {
	ID           string `json:"id"`
	URL          string `json:"url"` // public base address, https://...
	TokenHash    string `json:"token_hash"`
	MaxListeners int    `json:"max_listeners,omitempty"`
	Paused       bool   `json:"paused,omitempty"` // gets no new listeners
}

// Block refuses an address range until a point in time.
type Block struct {
	Prefix netip.Prefix `json:"prefix"`
	Until  time.Time    `json:"until"`
}

// Player is the look of the ready-made web player.
type Player struct {
	Accent     string `json:"accent,omitempty"`     // #rrggbb
	Background string `json:"background,omitempty"` // #rrggbb
	Logo       string `json:"logo,omitempty"`       // file relative to fallback_dir
	Mount      string `json:"mount,omitempty"`      // default: first mount
}

// Page is the public page of a station at /{station}.
type Page struct {
	Enabled bool   `json:"enabled,omitempty"`
	About   string `json:"about,omitempty"` // plain text
	Links   []Link `json:"links,omitempty"`
	// NoCovers stops looking up covers of songs at music services.
	NoCovers bool `json:"no_covers,omitempty"`
}

type Link struct {
	Label string `json:"label"`
	URL   string `json:"url"`
}

// Validate checks texts and links.
func (p *Page) Validate() error {
	if len(p.Links) > 12 || utf8.RuneCountInString(p.About) > 4000 {
		return errors.New("the text or the list of links is too long")
	}
	for _, l := range p.Links {
		u, err := url.Parse(l.URL)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || len(l.URL) > 500 {
			return fmt.Errorf("%q is not a web address", l.URL)
		}
		if strings.TrimSpace(l.Label) == "" || utf8.RuneCountInString(l.Label) > 60 {
			return errors.New("every link needs a short name")
		}
	}
	return nil
}

// TLS names the hosts that need a certificate.
type TLS struct {
	StreamDomain string `json:"stream_domain"`
	PanelDomain  string `json:"panel_domain"`
	Email        string `json:"email"`
	// PlainListeners keeps serving listeners on port 80 instead of redirecting them.
	PlainListeners bool `json:"plain_listeners"`
}

// Domains returns the configured host names.
func (t TLS) Domains() (d []string) {
	for _, s := range []string{t.StreamDomain, t.PanelDomain} {
		if s != "" && !slices.Contains(d, s) {
			d = append(d, s)
		}
	}
	return d
}

// Limits apply to the whole server. Zero means unlimited.
type Limits struct {
	MaxListeners        int     `json:"max_listeners"`
	MaxListenersPerIP   int     `json:"max_listeners_per_ip"`
	AccessLogDays       float64 `json:"access_log_days"`
	PublicStatus        *bool   `json:"public_status"`
	AuthFailures        int     `json:"auth_failures"`
	AuthWindowSeconds   Seconds `json:"auth_window_seconds"`
	StatusHidesListener bool    `json:"status_hides_listeners"`
	Archive5651         bool    `json:"archive_5651"`     // keep access records until the archive has them
	LogHLSRequests      bool    `json:"log_hls_requests"` // one access record per request instead of per session

	// For the video service; engines of an older version do not know them.
	MaxViewers int `json:"max_viewers,omitempty"`
	VideoMbps  int `json:"video_mbps,omitempty"` // no new viewers while more than this is sent
}

// KindVideo marks a station that sends video. Radio stations have no kind,
// because engines of an older version do not know this field.
const KindVideo = "video"

type Station struct {
	ID                 string `json:"id"`
	Kind               string `json:"kind,omitempty"`
	Name               string `json:"name"`
	Description        string `json:"description,omitempty"`
	Genre              string `json:"genre,omitempty"`
	URL                string `json:"url,omitempty"`
	Disabled           bool   `json:"disabled,omitempty"`
	SourcePasswordHash string `json:"source_password_hash"`
	MetadataCharset    string `json:"metadata_charset,omitempty"`
	MaxListeners       int    `json:"max_listeners,omitempty"`
	MaxBitrateKbps     int    `json:"max_bitrate_kbps,omitempty"`
	DisableHLS         bool   `json:"disable_hls,omitempty"`
	Renditions         []int  `json:"renditions,omitempty"` // bit rates of extra HLS qualities, in kbps
	// NoNewListeners is set when the monthly traffic quota is used up.
	NoNewListeners bool    `json:"no_new_listeners,omitempty"`
	Player         Player  `json:"player,omitzero"`
	Page           Page    `json:"page,omitzero"`
	Mounts         []Mount `json:"mounts"`
	Video          *Video  `json:"video,omitempty"` // only sent to the video service
}

// Video are the settings of a video station.
type Video struct {
	LowLatency bool `json:"low_latency,omitempty"`
	Realtime   bool `json:"realtime,omitempty"`  // also by WebRTC, with less than a second
	Record     bool `json:"record,omitempty"`    // keep every broadcast
	Publish    bool `json:"publish,omitempty"`   // show new recordings on the page
	KeepDays   int  `json:"keep_days,omitempty"` // 0: until the space is needed
	RecordGB   int  `json:"record_gb,omitempty"` // space for all recordings of the station

	Qualities []int `json:"qualities,omitempty"` // heights of smaller versions
	// Backup is a prepared video that viewers see while the encoder is gone.
	Backup        string `json:"backup,omitempty"`
	BackupMinutes int    `json:"backup_minutes,omitempty"` // for so long at most

	// SRTPassphrase is empty when the station does not take SRT. Encoders name
	// the station and prove with it that they may send.
	SRTPassphrase string `json:"srt_passphrase,omitempty"`
	// Targets are other platforms that get the stream, too.
	Targets []VideoTarget `json:"targets,omitempty"`
}

// VideoTarget is another server that takes the stream by RTMP.
type VideoTarget struct {
	ID  string `json:"id"`
	URL string `json:"url"`
	Key string `json:"key,omitempty"`
}

// MaxVideoKbps is the largest bit rate that a video station can be allowed.
const MaxVideoKbps = 50_000

// IsVideo reports whether the station sends video.
func (s *Station) IsVideo() bool { return s.Kind == KindVideo }

// MaxRenditions is the number of extra HLS qualities a station may have.
const MaxRenditions = 3

type Mount struct {
	Name          string   `json:"name"`
	Aliases       []string `json:"aliases,omitempty"` // single-part names such as "radyo1"
	MaxListeners  int      `json:"max_listeners,omitempty"`
	FallbackMount string   `json:"fallback_mount,omitempty"`
	FallbackFile  string   `json:"fallback_file,omitempty"` // relative to fallback_dir
	FallbackTitle string   `json:"fallback_title,omitempty"`
	Hold          Seconds  `json:"hold_seconds,omitempty"`
	GiveUp        Seconds  `json:"give_up_seconds,omitempty"`
	Burst         Seconds  `json:"burst_seconds,omitempty"`
}

var (
	slugRE   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,62}$`)
	mountRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]{0,62}$`)
	aliasRE  = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,126}$`)
	colorRE  = regexp.MustCompile(`^#[0-9a-f]{6}$`)
	tokenRE  = regexp.MustCompile(`^[0-9a-f]{64}$`)
	domainRE = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z0-9-]{2,63}$`)
	reserved = map[string]bool{"admin": true, "api": true, "status-json.xsl": true, "status.xsl": true, "favicon.ico": true,
		"robots.txt": true, "player": true, "player-assets": true, "video-assets": true, "stations": true, "assets": true, "healthz": true, "metrics": true}
	reservedMounts = map[string]bool{"player": true, "api": true, "assets": true, "hls.m3u8": true, "logo": true, "nowplaying.json": true, "listen.m3u": true, "manifest.webmanifest": true}
)

// ValidStationID reports whether s may be used in a public address.
func ValidStationID(s string) bool { return slugRE.MatchString(s) && !reserved[s] }

// ValidMountName reports whether s may be used in a public address.
func ValidMountName(s string) bool { return mountRE.MatchString(s) && !reservedMounts[s] }

// AutoAlias is the single-part name every mount gets for encoders that cannot
// send two-part names. It is unambiguous because ids never contain "_".
func AutoAlias(station, mount string) string { return station + "_" + mount }

// Validate checks the snapshot and fills in defaults.
func (s *Snapshot) Validate() error {
	if s.Limits.AccessLogDays <= 0 {
		s.Limits.AccessLogDays = 7
	}
	if s.Limits.AuthFailures <= 0 {
		s.Limits.AuthFailures = 10
	}
	if s.Limits.AuthWindowSeconds <= 0 {
		s.Limits.AuthWindowSeconds = 300
	}
	var errs []error
	bad := func(format string, a ...any) { errs = append(errs, fmt.Errorf(format, a...)) }
	for _, d := range s.TLS.Domains() {
		if !domainRE.MatchString(d) || len(d) > 253 {
			bad("invalid domain %q", d)
		}
	}
	if s.TLS.StreamDomain != "" && s.TLS.StreamDomain == s.TLS.PanelDomain {
		bad("stream_domain and panel_domain must differ")
	}
	if len(s.HomePage) > MaxHomePage {
		bad("the home page is larger than %d KB", MaxHomePage>>10)
	}
	if k := s.Cluster.HLSKey; k != "" && !tokenRE.MatchString(k) {
		bad("cluster: hls_key must have 64 hex digits")
	}
	if o := s.Cluster.Origin; o != nil && (!cluster.ValidAddress(o.Address) || !tokenRE.MatchString(o.Fingerprint) || !tokenRE.MatchString(o.Token)) {
		bad("cluster: address, fingerprint or token of the main server is not valid")
	}
	for i, x := range s.Cluster.Edges {
		u, err := url.Parse(x.URL)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.User != nil || strings.ContainsAny(x.URL, " ;,'\"") {
			bad("edge %s: %q is not a base address such as https://edge1.example.com", x.ID, x.URL)
		}
		if !ValidStationID(x.ID) || !tokenRE.MatchString(x.TokenHash) || slices.ContainsFunc(s.Cluster.Edges[:i], func(y Edge) bool { return y.ID == x.ID }) {
			bad("edge %q: invalid or repeated id, or no token", x.ID)
		}
	}
	names := map[string]string{} // first path segment -> owner
	for i := range s.Stations {
		if id := s.Stations[i].ID; names[id] != "" {
			bad("station %q is defined twice", id)
		} else {
			names[id] = "station " + id
		}
	}
	for _, st := range s.Stations { // the automatic names of all stations go before any chosen alias
		for _, m := range st.Mounts {
			if a := AutoAlias(st.ID, m.Name); names[a] == "" {
				names[a] = "mount " + st.ID + "/" + m.Name
			}
		}
	}
	for i := range s.Stations {
		st := &s.Stations[i]
		if !ValidStationID(st.ID) {
			bad("station id %q: use lower-case letters, digits and '-'", st.ID)
		}
		if st.Name == "" {
			st.Name = st.ID
		}
		if st.Kind != "" && st.Kind != KindVideo || st.IsVideo() && len(st.Mounts) > 0 {
			bad("station %s: unknown kind %q, or a video station with mounts", st.ID, st.Kind)
		}
		if st.IsVideo() && (st.MaxBitrateKbps < 0 || st.MaxBitrateKbps > MaxVideoKbps) {
			bad("station %s: at most %d kbps are possible", st.ID, MaxVideoKbps)
		}
		if st.SourcePasswordHash != "" && !auth.ValidHash(st.SourcePasswordHash) {
			bad("station %s: source_password_hash is not an argon2id hash", st.ID)
		}
		if st.MetadataCharset == "" {
			st.MetadataCharset = "windows-1254"
		}
		if !stream.KnownCharset(st.MetadataCharset) {
			bad("station %s: unknown charset %q", st.ID, st.MetadataCharset)
		}
		for _, c := range []string{st.Player.Accent, st.Player.Background} {
			if c != "" && !colorRE.MatchString(c) {
				bad("station %s: invalid colour %q", st.ID, c)
			}
		}
		if st.Player.Logo != "" && !filepath.IsLocal(st.Player.Logo) {
			bad("station %s: logo must be a relative path", st.ID)
		}
		if err := st.Page.Validate(); err != nil {
			bad("station %s: page: %v", st.ID, err)
		}
		if len(st.Renditions) > MaxRenditions {
			bad("station %s: at most %d extra qualities", st.ID, MaxRenditions)
		}
		for i, k := range st.Renditions {
			if !slices.Contains(media.LiveBitrates, k) || slices.Contains(st.Renditions[:i], k) {
				bad("station %s: extra quality of %d kbps is not possible", st.ID, k)
			}
		}
		mounts := map[string]bool{}
		for _, m := range st.Mounts {
			if !ValidMountName(m.Name) {
				bad("station %s: invalid mount name %q", st.ID, m.Name)
			}
			if mounts[m.Name] {
				bad("station %s: mount %q is defined twice", st.ID, m.Name)
			}
			mounts[m.Name] = true
		}
		for j := range st.Mounts {
			m := &st.Mounts[j]
			if m.FallbackMount != "" && (!mounts[m.FallbackMount] || m.FallbackMount == m.Name) {
				bad("mount %s/%s: fallback_mount %q is not another mount of the station", st.ID, m.Name, m.FallbackMount)
			}
			if m.FallbackFile != "" && !filepath.IsLocal(m.FallbackFile) {
				bad("mount %s/%s: fallback_file must be a relative path", st.ID, m.Name)
			}
			if m.Hold < 0 || m.GiveUp < 0 || m.Burst < 0 || m.Hold > 300 || m.GiveUp > 3600 || m.Burst > 15 {
				bad("mount %s/%s: a time setting is out of range", st.ID, m.Name)
			}
			for _, a := range m.Aliases {
				if !aliasRE.MatchString(a) || reserved[a] {
					bad("mount %s/%s: invalid alias %q", st.ID, m.Name, a)
				}
				if o := names[a]; o != "" && o != "station "+st.ID && o != "mount "+st.ID+"/"+m.Name {
					bad("alias %q is already used by %s", a, o)
				}
				if names[a] == "" {
					names[a] = "mount " + st.ID + "/" + m.Name
				}
			}
		}
	}
	return errors.Join(errs...)
}

func decodeStrict(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("data after the JSON value")
	}
	return nil
}

// LoadEngine reads engine.json; relative paths are resolved against its folder.
func LoadEngine(path string) (*Engine, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	e := &Engine{}
	if err := decodeStrict(b, e); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// These differ between servers that share one configuration file.
	for k, p := range map[string]*string{"SERVER_ID": &e.ServerID, "SERVER_HOSTNAME": &e.Hostname, "SOURCE_CODE_URL": &e.SourceURL, "CLUSTER_ADDRESS": &e.ClusterAddress, "VIDEO_DIR": &e.VideoDir} {
		if v := os.Getenv(k); v != "" {
			*p = v
		}
	}
	for k, p := range map[string]*[]string{"RTMP_LISTEN": &e.RTMPListen, "SRT_LISTEN": &e.SRTListen} {
		if v := os.Getenv(k); v != "" {
			*p = strings.Split(v, ",")
		}
	}
	return e, e.SetDefaults(filepath.Dir(path))
}

func (e *Engine) SetDefaults(base string) error {
	str := func(p *string, v string) {
		if *p == "" {
			*p = v
		}
	}
	str(&e.ServerID, "srv1")
	str(&e.Hostname, "localhost")
	str(&e.DataDir, "data")
	if len(e.Listen) == 0 {
		e.Listen = []string{":8000"}
	}
	if !filepath.IsAbs(e.DataDir) {
		e.DataDir = filepath.Join(base, e.DataDir)
	}
	str(&e.StationsFile, filepath.Join(e.DataDir, "stations.json"))
	str(&e.FallbackDir, filepath.Join(e.DataDir, "fallback"))
	str(&e.GeoDir, filepath.Join(e.DataDir, "geo"))
	for _, p := range []*string{&e.StationsFile, &e.FallbackDir, &e.GeoDir} {
		if !filepath.IsAbs(*p) {
			*p = filepath.Join(base, *p)
		}
	}
	if e.SendBufferBytes <= 0 {
		e.SendBufferBytes = 64 << 10
	}
	if e.WriteTimeout <= 0 {
		e.WriteTimeout = 20
	}
	if e.SourceTimeout <= 0 {
		e.SourceTimeout = 10
	}
	if e.MaxConnections <= 0 {
		e.MaxConnections = 50000
	}
	if e.MaxPerAddress <= 0 {
		e.MaxPerAddress = max(e.MaxConnections/10, 1)
	}
	if e.SpoolMaxBytes <= 0 {
		e.SpoolMaxBytes = 10 << 30
	}
	if !regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`).MatchString(e.ServerID) {
		return fmt.Errorf("invalid server_id %q", e.ServerID)
	}
	if strings.ContainsAny(e.Hostname, "/ \r\n") {
		return fmt.Errorf("invalid hostname %q", e.Hostname)
	}
	if (e.TLS.CertFile == "") != (e.TLS.KeyFile == "") {
		return errors.New("tls: cert_file and key_file belong together")
	}
	for _, s := range e.ProxyProtocol {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return fmt.Errorf("proxy_protocol: %w", err)
		}
		e.Senders = append(e.Senders, p.Masked())
	}
	for _, s := range e.TrustedProxies {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return fmt.Errorf("trusted_proxies: %w", err)
		}
		e.proxies = append(e.proxies, p.Masked())
	}
	return nil
}

func ParseSnapshot(b []byte) (*Snapshot, error) {
	s := &Snapshot{}
	if err := decodeStrict(b, s); err != nil {
		return nil, err
	}
	return s, s.Validate()
}

func LoadSnapshot(path string) (*Snapshot, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s, err := ParseSnapshot(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return s, nil
}

// WriteFileAtomic replaces path so that a crash leaves the old or the new content.
func WriteFileAtomic(path string, b []byte, perm os.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if err == nil {
		err = f.Chmod(perm)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
