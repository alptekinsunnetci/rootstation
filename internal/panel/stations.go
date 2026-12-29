package panel

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/config"
	"rootstation.com/broadcast-server/internal/media"
	"rootstation.com/broadcast-server/internal/transcode"
)

type stationMount struct {
	Name          string  `json:"name"`
	Alias         string  `json:"alias"`
	AutoAlias     string  `json:"auto_alias"`
	MaxListeners  int     `json:"max_listeners"`
	FallbackMount string  `json:"fallback_mount"`
	UseFile       bool    `json:"use_backup_file"`
	FallbackTitle string  `json:"fallback_title"`
	Hold          float32 `json:"hold_seconds"`
	GiveUp        float32 `json:"give_up_seconds"`

	Live *engineMount `json:"live"`

	codec                         string
	sampleRate, channels, bitrate int
}

type backupFile struct {
	Name     string          `json:"name"`
	Size     int64           `json:"size"`
	Uploaded time.Time       `json:"uploaded_at"`
	Variants []backupVariant `json:"variants"`

	path string
}

type backupVariant struct {
	Codec      string  `json:"codec"`
	SampleRate int     `json:"sample_rate"`
	Channels   int     `json:"channels"`
	Bitrate    int     `json:"bitrate_kbps"`
	Status     string  `json:"status"`
	Error      string  `json:"error,omitempty"`
	Seconds    float32 `json:"seconds"`

	path string
	made time.Time
}

type quotas struct {
	MaxListeners     int `json:"max_listeners"`
	MaxMounts        int `json:"max_mounts"`
	MaxBitrateKbps   int `json:"max_bitrate_kbps"`
	MonthlyTrafficGB int `json:"monthly_traffic_gb"`
}

type station struct {
	ID               string         `json:"id"`
	Kind             string         `json:"kind"` // radio or video
	ServerID         string         `json:"server_id"`
	Name             string         `json:"name"`
	Description      string         `json:"description"`
	Genre            string         `json:"genre"`
	URL              string         `json:"url"`
	Disabled         bool           `json:"disabled"`
	Charset          string         `json:"metadata_charset"`
	HLS              bool           `json:"hls_enabled"`
	Renditions       []int          `json:"renditions"` // extra HLS qualities in kbps
	Quotas           quotas         `json:"quotas"`
	PlayerAccent     string         `json:"player_accent"`
	PlayerBackground string         `json:"player_background"`
	PlayerMount      string         `json:"player_mount"`
	HasLogo          bool           `json:"has_logo"`
	TrafficBytes     int64          `json:"traffic_bytes_month"`
	OverQuota        bool           `json:"over_quota"`
	Mounts           []stationMount `json:"mounts"`
	Backup           *backupFile    `json:"backup_file"`
	Page             config.Page    `json:"page"`
	Video            *config.Video  `json:"video,omitempty"` // settings of a video station
	Live             *engineMount   `json:"live,omitempty"`  // of a video station
	SRT              bool           `json:"srt,omitempty"`   // it takes SRT
	Targets          []videoTarget  `json:"targets,omitempty"`

	passwordHash, logo, srtSecret string
}

func month(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), 1, 0, 0, 0, 0, time.UTC)
}

// loadStations reads stations with everything that belongs to them. A nil id
// list means all.
func loadStations(ctx context.Context, q querier, ids []string) ([]*station, error) {
	rows, err := q.Query(ctx, `SELECT s.id, kind, video, server_id, name, description, genre, url, disabled, metadata_charset, hls_enabled, renditions,
		max_listeners, max_mounts, max_bitrate_kbps, monthly_traffic_gb, player_accent, player_background, player_mount, logo,
		page_enabled, page_about, page_links, page_no_covers, source_password_hash, srt_secret, coalesce(t.bytes, 0)
		FROM stations s LEFT JOIN traffic_monthly t ON t.station_id = s.id AND t.month = $2
		WHERE $1::text[] IS NULL OR s.id = ANY ($1) ORDER BY s.id`, ids, month(time.Now()))
	if err != nil {
		return nil, err
	}
	byID := map[string]*station{}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (*station, error) {
		s := &station{Mounts: []stationMount{}}
		err := r.Scan(&s.ID, &s.Kind, &s.Video, &s.ServerID, &s.Name, &s.Description, &s.Genre, &s.URL, &s.Disabled, &s.Charset, &s.HLS, &s.Renditions,
			&s.Quotas.MaxListeners, &s.Quotas.MaxMounts, &s.Quotas.MaxBitrateKbps, &s.Quotas.MonthlyTrafficGB,
			&s.PlayerAccent, &s.PlayerBackground, &s.PlayerMount, &s.logo, &s.Page.Enabled, &s.Page.About, &s.Page.Links, &s.Page.NoCovers, &s.passwordHash, &s.srtSecret, &s.TrafficBytes)
		s.SRT = s.srtSecret != ""
		if s.Kind != config.KindVideo {
			s.Video = nil
		}
		s.HasLogo = s.logo != ""
		s.OverQuota = s.Quotas.MonthlyTrafficGB > 0 && s.TrafficBytes >= int64(s.Quotas.MonthlyTrafficGB)*1e9
		byID[s.ID] = s
		return s, err
	})
	if err != nil {
		return nil, err
	}
	rows, err = q.Query(ctx, `SELECT station_id, name, alias, max_listeners, fallback_mount, use_fallback_file, fallback_title, hold_seconds, give_up_seconds,
		codec, sample_rate, channels, bitrate_kbps FROM mounts WHERE $1::text[] IS NULL OR station_id = ANY ($1) ORDER BY station_id, position, name`, ids)
	if err != nil {
		return nil, err
	}
	var sid string
	var m stationMount
	if _, err = pgx.ForEachRow(rows, []any{&sid, &m.Name, &m.Alias, &m.MaxListeners, &m.FallbackMount, &m.UseFile, &m.FallbackTitle, &m.Hold, &m.GiveUp,
		&m.codec, &m.sampleRate, &m.channels, &m.bitrate}, func() error {
		if s := byID[sid]; s != nil {
			m.AutoAlias = config.AutoAlias(sid, m.Name)
			s.Mounts = append(s.Mounts, m)
		}
		return nil
	}); err != nil {
		return nil, err
	}
	if err := loadTargets(ctx, q, ids, byID); err != nil {
		return nil, err
	}
	rows, err = q.Query(ctx, `SELECT station_id, name, path, size, uploaded_at FROM backup_files WHERE $1::text[] IS NULL OR station_id = ANY ($1)`, ids)
	if err != nil {
		return nil, err
	}
	var f backupFile
	if _, err = pgx.ForEachRow(rows, []any{&sid, &f.Name, &f.path, &f.Size, &f.Uploaded}, func() error {
		if s := byID[sid]; s != nil {
			c := f
			c.Variants = []backupVariant{}
			s.Backup = &c
		}
		return nil
	}); err != nil {
		return nil, err
	}
	rows, err = q.Query(ctx, `SELECT station_id, codec, sample_rate, channels, bitrate_kbps, path, status, error, seconds, updated_at FROM backup_variants WHERE $1::text[] IS NULL OR station_id = ANY ($1) ORDER BY codec, sample_rate`, ids)
	if err != nil {
		return nil, err
	}
	var v backupVariant
	_, err = pgx.ForEachRow(rows, []any{&sid, &v.Codec, &v.SampleRate, &v.Channels, &v.Bitrate, &v.path, &v.Status, &v.Error, &v.Seconds, &v.made}, func() error {
		if s := byID[sid]; s != nil && s.Backup != nil {
			s.Backup.Variants = append(s.Backup.Variants, v)
		}
		return nil
	})
	return list, err
}

// backupVideo returns the converted backup of a video station.
func (s *station) backupVideo() *backupVariant {
	if s.Backup != nil && s.Kind == config.KindVideo {
		for i, v := range s.Backup.Variants {
			if v.Codec == media.CodecVideo {
				return &s.Backup.Variants[i]
			}
		}
	}
	return nil
}

// variant returns the converted backup file that fits the mount's format.
func (s *station) variant(m *stationMount) *backupVariant {
	if s.Backup == nil || !m.UseFile {
		return nil
	}
	for i, v := range s.Backup.Variants {
		if v.Codec == m.codec && v.SampleRate == m.sampleRate && v.Channels == m.channels {
			return &s.Backup.Variants[i]
		}
	}
	return nil
}

// buildSnapshot turns the database into the configuration of the engine and
// the video service, see engineSnapshot and videoSnapshot. It fails if the
// result would not be valid, so callers can undo a bad change.
func (s *Server) buildSnapshot(ctx context.Context, q querier) (*config.Snapshot, error) {
	set, err := loadSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	pub := set.Limits.PublicStatus
	snap := &config.Snapshot{TLS: set.TLS, HomePage: set.Home.HTML, Directory: set.Home.Directory, Limits: config.Limits{
		MaxListeners: set.Limits.MaxListeners, MaxListenersPerIP: set.Limits.MaxListenersPerIP, PublicStatus: &pub,
		StatusHidesListener: set.Limits.HideListeners, AccessLogDays: float64(set.Retention.IPDays),
		Archive5651: set.Law5651.Enabled, LogHLSRequests: set.Law5651.Enabled && set.Law5651.PerRequestHLS,
		MaxViewers: set.Limits.MaxViewers, VideoMbps: set.Limits.VideoMbps,
	}}
	rows, err := q.Query(ctx, `SELECT prefix, expires_at FROM ip_blocks WHERE expires_at > now() ORDER BY id`)
	if err != nil {
		return nil, err
	}
	var b config.Block
	if _, err := pgx.ForEachRow(rows, []any{&b.Prefix, &b.Until}, func() error {
		b.Until = b.Until.UTC()
		snap.Blocks = append(snap.Blocks, b)
		return nil
	}); err != nil {
		return nil, err
	}
	list, err := loadStations(ctx, q, nil)
	if err != nil {
		return nil, err
	}
	for _, st := range list {
		c := config.Station{
			ID: st.ID, Name: st.Name, Description: st.Description, Genre: st.Genre, URL: st.URL, Disabled: st.Disabled,
			SourcePasswordHash: st.passwordHash, MetadataCharset: st.Charset, MaxListeners: st.Quotas.MaxListeners,
			MaxBitrateKbps: st.Quotas.MaxBitrateKbps, DisableHLS: !st.HLS, Renditions: st.Renditions, NoNewListeners: st.OverQuota,
			Player: config.Player{Accent: st.PlayerAccent, Background: st.PlayerBackground, Mount: st.PlayerMount, Logo: st.logo},
		}
		if st.Kind == config.KindVideo {
			v := *st.Video
			if b := st.backupVideo(); b != nil && b.Status == "ready" {
				v.Backup = b.path
			}
			s.videoSecrets(st, &v)
			c.Kind, c.Video = st.Kind, &v
			c.DisableHLS, c.Renditions, c.Player.Mount = false, nil, "" // of radio only
		}
		if st.Page.Enabled { // engines of an older version do not know it
			c.Page = st.Page
		}
		for i := range st.Mounts {
			m := &st.Mounts[i]
			cm := config.Mount{Name: m.Name, MaxListeners: m.MaxListeners, FallbackMount: m.FallbackMount, FallbackTitle: m.FallbackTitle,
				Hold: config.Seconds(m.Hold), GiveUp: config.Seconds(m.GiveUp)}
			if m.Alias != "" {
				cm.Aliases = []string{m.Alias}
			}
			if v := st.variant(m); v != nil && v.Status == "ready" {
				cm.FallbackFile = v.path
			}
			c.Mounts = append(c.Mounts, cm)
		}
		snap.Stations = append(snap.Stations, c)
	}
	if err := s.addCluster(ctx, q, snap); err != nil {
		return nil, err
	}
	return snap, snap.Validate()
}

// station loads the station in the path if the user may see it.
func (c *call) station(q querier) (*station, error) {
	id := c.R.PathValue("id")
	if !c.User.admin() && !slices.Contains(c.User.Stations, id) {
		return nil, errNotFound // do not reveal which ids exist
	}
	l, err := loadStations(c.ctx(), q, []string{id})
	if err != nil {
		return nil, err
	}
	if len(l) == 0 {
		return nil, errNotFound
	}
	return l[0], nil
}

// change runs f on the station in a transaction and keeps the result only if
// it yields a valid engine configuration.
func (c *call) change(action string, f func(tx pgx.Tx, s *station) (detail any, err error)) error {
	err := c.tx(func(tx pgx.Tx) error {
		if _, err := tx.Exec(c.ctx(), `SELECT 1 FROM stations WHERE id = $1 FOR UPDATE`, c.R.PathValue("id")); err != nil {
			return err
		}
		s, err := c.station(tx)
		if err != nil {
			return err
		}
		detail, err := f(tx, s)
		if err != nil {
			return err
		}
		if _, err := c.S.buildSnapshot(c.ctx(), tx); err != nil {
			return invalid("%v", err)
		}
		return c.audit(tx, action, s.ID, detail)
	})
	if err == nil {
		c.S.changed()
		poke(c.S.filesNow)
	}
	return err
}

func (c *call) attachLive(list ...*station) {
	if st := c.S.videoStatus(); st != nil {
		for i, m := range st.Mounts {
			for _, s := range list {
				if s.ID == m.Station {
					s.Live = &st.Mounts[i]
				}
			}
		}
	}
	st := c.S.live.Load()
	if st == nil {
		return
	}
	live := map[string]*engineMount{}
	for _, m := range st.Mounts {
		live[m.Station+"/"+m.Mount] = &m
	}
	for _, e := range c.S.edgeList() {
		if st := e.status(); st != nil {
			for _, r := range st.Mounts {
				if m := live[r.Station+"/"+r.Mount]; m != nil {
					m.add(r)
				}
			}
		}
	}
	for _, s := range list {
		if s.Kind == config.KindVideo {
			continue
		}
		for i := range s.Mounts {
			s.Mounts[i].Live = live[s.ID+"/"+s.Mounts[i].Name]
		}
	}
}

func (c *call) visible() ([]*station, error) {
	var ids []string // nil: all
	if !c.User.admin() {
		ids = append([]string{}, c.User.Stations...)
	}
	list, err := loadStations(c.ctx(), c.S.db, ids)
	if err != nil {
		return nil, err
	}
	c.attachLive(list...)
	return list, nil
}

func (c *call) stationList() error {
	list, err := c.visible()
	if err != nil {
		return err
	}
	return c.json(append([]*station{}, list...))
}

func (c *call) stationGet() error {
	s, err := c.station(c.S.db)
	if err != nil {
		return err
	}
	c.attachLive(s)
	set, err := c.S.settings(c.ctx())
	if err != nil {
		return err
	}
	return c.json(struct {
		*station
		Connection connection `json:"connection"`
	}{s, connectionInfo(set)})
}

// connection is what an encoder needs to know about the server.
type connection struct {
	Host      string `json:"host"`
	Port      int    `json:"port"`
	TLS       bool   `json:"tls"`
	PlainPort int    `json:"plain_port"`
	PublicURL string `json:"public_url"`
	RTMPPort  int    `json:"rtmp_port"` // for encoders of video that do not use TLS
	SRTPort   int    `json:"srt_port"`
}

const (
	rtmpPort = 1935
	srtPort  = 9000
)

func connectionInfo(set *settings) connection {
	if d := set.TLS.StreamDomain; d != "" {
		return connection{Host: d, Port: 443, TLS: true, PlainPort: 8000, PublicURL: "https://" + d, RTMPPort: rtmpPort, SRTPort: srtPort}
	}
	return connection{Host: "", Port: 8000, PlainPort: 8000, RTMPPort: rtmpPort, SRTPort: srtPort}
}

func newStationPassword() (plain, hash string, err error) {
	plain = randomToken(20)
	hash, err = auth.HashPassword(plain)
	return
}

func (c *call) stationCreate() error {
	var in struct {
		ID     string  `json:"id"`
		Kind   string  `json:"kind"` // empty: radio
		Name   string  `json:"name"`
		Owners []int64 `json:"owners"`
		Quotas *quotas `json:"quotas"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	if !config.ValidStationID(in.ID) {
		return fail(http.StatusBadRequest, "station_id", "use lower-case letters, digits and '-'")
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name == "" {
		in.Name = in.ID
	}
	q := quotas{MaxMounts: 2, MaxBitrateKbps: 320}
	switch in.Kind {
	case "":
		in.Kind = radioKind
	case radioKind:
	case config.KindVideo:
		q = quotas{MaxMounts: 1, MaxBitrateKbps: defaultVideoKbps}
		if err := c.S.videoReady(); err != nil {
			return err
		}
	default:
		return invalid("unknown kind %q", in.Kind)
	}
	if in.Quotas != nil {
		q = *in.Quotas
	}
	pw, hash, err := newStationPassword()
	if err != nil {
		return err
	}
	err = c.tx(func(tx pgx.Tx) error {
		var used bool
		if err := tx.QueryRow(c.ctx(), `SELECT EXISTS (SELECT 1 FROM deleted_stations WHERE id = $1)`, in.ID).Scan(&used); err != nil {
			return err
		} else if used {
			return fail(http.StatusConflict, "station_id_used", "a deleted station had this id; its reports and records would belong to the new one")
		}
		if _, err := tx.Exec(c.ctx(), `INSERT INTO stations (id, server_id, name, source_password_hash, max_listeners, max_mounts, max_bitrate_kbps, monthly_traffic_gb, kind)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`, in.ID, c.S.cfg.ServerID, in.Name, hash, q.MaxListeners, q.MaxMounts, q.MaxBitrateKbps, q.MonthlyTrafficGB, in.Kind); err != nil {
			return err
		}
		if in.Kind == radioKind {
			if _, err := tx.Exec(c.ctx(), `INSERT INTO mounts (station_id, name, alias) VALUES ($1, 'canli', $1)`, in.ID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(c.ctx(), `INSERT INTO station_owners (station_id, user_id) SELECT $1, unnest($2::bigint[])`, in.ID, in.Owners); err != nil {
			return err
		}
		if _, err := c.S.buildSnapshot(c.ctx(), tx); err != nil {
			return invalid("%v", err)
		}
		return c.audit(tx, "station_created", in.ID, map[string]any{"name": in.Name, "kind": in.Kind, "quotas": q})
	})
	if err != nil {
		return err
	}
	c.S.changed()
	c.W.WriteHeader(http.StatusCreated)
	out := passwordAnswer(in.ID, in.Kind, pw)
	out["id"] = in.ID
	return c.json(out)
}

// passwordAnswer shows a new password, the only time that this happens.
func passwordAnswer(id, kind, pw string) map[string]string {
	if kind == config.KindVideo {
		return map[string]string{"stream_key": streamKey(id, pw)}
	}
	return map[string]string{"source_password": pw}
}

func (c *call) stationUpdate() error {
	var in struct {
		Name             string `json:"name"`
		Description      string `json:"description"`
		Genre            string `json:"genre"`
		URL              string `json:"url"`
		Charset          string `json:"metadata_charset"`
		HLS              bool   `json:"hls_enabled"`
		PlayerAccent     string `json:"player_accent"`
		PlayerBackground string `json:"player_background"`
		PlayerMount      string `json:"player_mount"`

		Video *struct {
			LowLatency    bool  `json:"low_latency"`
			Realtime      *bool `json:"realtime,omitempty"`
			BackupMinutes *int  `json:"backup_minutes,omitempty"`
		} `json:"video,omitempty"` // only of video stations; missing: unchanged
	}
	if err := c.read(&in); err != nil {
		return err
	}
	if in.Name = strings.TrimSpace(in.Name); in.Name == "" || len(in.Name) > 200 || len(in.Description) > 1000 || len(in.Genre) > 200 || len(in.URL) > 500 {
		return invalid("a name is required and texts must not be too long")
	}
	if in.URL != "" && !strings.HasPrefix(in.URL, "https://") && !strings.HasPrefix(in.URL, "http://") {
		return invalid("the web address must start with http:// or https://")
	}
	err := c.change("station_updated", func(tx pgx.Tx, s *station) (any, error) {
		if in.PlayerMount != "" && !slices.ContainsFunc(s.Mounts, func(m stationMount) bool { return m.Name == in.PlayerMount }) {
			return nil, invalid("unknown mount %q", in.PlayerMount)
		}
		if s.Kind == config.KindVideo && in.Video != nil {
			v := *s.Video
			v.LowLatency = in.Video.LowLatency
			if in.Video.Realtime != nil {
				v.Realtime = *in.Video.Realtime
			}
			if m := in.Video.BackupMinutes; m != nil {
				if v.BackupMinutes = *m; *m < 0 || *m > 24*60 {
					return nil, invalid("the backup video can play for at most a day")
				}
			}
			if err := saveVideo(c, tx, s.ID, &v); err != nil {
				return nil, err
			}
		}
		_, err := tx.Exec(c.ctx(), `UPDATE stations SET name = $2, description = $3, genre = $4, url = $5, metadata_charset = $6, hls_enabled = $7,
			player_accent = $8, player_background = $9, player_mount = $10 WHERE id = $1`,
			s.ID, in.Name, in.Description, in.Genre, in.URL, in.Charset, in.HLS, strings.ToLower(in.PlayerAccent), strings.ToLower(in.PlayerBackground), in.PlayerMount)
		return in, err
	})
	if err != nil {
		return err
	}
	return c.done()
}

// stationPage changes the public page.
func (c *call) stationPage() error {
	var in config.Page
	if err := c.read(&in); err != nil {
		return err
	}
	in.About = strings.TrimSpace(strings.ReplaceAll(in.About, "\x00", ""))
	for i := range in.Links {
		l := &in.Links[i]
		l.Label, l.URL = strings.TrimSpace(l.Label), strings.TrimSpace(l.URL)
	}
	if err := in.Validate(); err != nil { // also when it is off, or it could not be switched on later
		return invalid("%v", err)
	}
	err := c.change("station_page", func(tx pgx.Tx, s *station) (any, error) {
		_, err := tx.Exec(c.ctx(), `UPDATE stations SET page_enabled = $2, page_about = $3, page_links = $4, page_no_covers = $5 WHERE id = $1`, s.ID, in.Enabled, in.About, append([]config.Link{}, in.Links...), in.NoCovers)
		return map[string]any{"enabled": in.Enabled, "links": in.Links, "covers": !in.NoCovers}, err
	})
	if err != nil {
		return err
	}
	return c.done()
}

func (c *call) stationAdminUpdate() error {
	var in struct {
		Disabled   bool   `json:"disabled"`
		Renditions []int  `json:"renditions"`
		Quotas     quotas `json:"quotas"`
		RecordGB   *int   `json:"record_gb,omitempty"` // only of video stations; missing: unchanged
		Qualities  *[]int `json:"qualities,omitempty"` // likewise
	}
	if err := c.read(&in); err != nil {
		return err
	}
	if in.RecordGB != nil && (*in.RecordGB < 0 || *in.RecordGB > maxRecordGB) {
		return invalid("the space for recordings must be between 0 and %d GB", maxRecordGB)
	}
	err := c.change("station_quota", func(tx pgx.Tx, s *station) (any, error) {
		if s.Kind == config.KindVideo && (in.RecordGB != nil || in.Qualities != nil) {
			v := *s.Video
			if in.RecordGB != nil {
				v.RecordGB = *in.RecordGB
			}
			if in.Qualities != nil {
				v.Qualities = *in.Qualities
				for _, h := range v.Qualities {
					if !slices.Contains(transcode.Heights, h) {
						return nil, invalid("unknown quality %d", h)
					}
				}
			}
			if err := saveVideo(c, tx, s.ID, &v); err != nil {
				return nil, err
			}
		}
		_, err := tx.Exec(c.ctx(), `UPDATE stations SET disabled = $2, max_listeners = $3, max_mounts = $4, max_bitrate_kbps = $5, monthly_traffic_gb = $6, renditions = $7 WHERE id = $1`,
			s.ID, in.Disabled, in.Quotas.MaxListeners, in.Quotas.MaxMounts, in.Quotas.MaxBitrateKbps, in.Quotas.MonthlyTrafficGB, append([]int{}, in.Renditions...))
		return in, err
	})
	if err != nil {
		return err
	}
	return c.done()
}

func (c *call) stationDelete() error {
	err := c.change("station_deleted", func(tx pgx.Tx, s *station) (any, error) {
		if _, err := tx.Exec(c.ctx(), `INSERT INTO deleted_stations (id) VALUES ($1)`, s.ID); err != nil {
			return nil, err
		}
		_, err := tx.Exec(c.ctx(), `DELETE FROM stations WHERE id = $1`, s.ID)
		return map[string]string{"name": s.Name}, err
	})
	if err != nil {
		return err
	}
	return c.done()
}

func (c *call) stationPassword() error {
	pw, hash, err := newStationPassword()
	if err != nil {
		return err
	}
	var out map[string]string
	err = c.change("source_password_reset", func(tx pgx.Tx, s *station) (any, error) {
		out = passwordAnswer(s.ID, s.Kind, pw)
		_, err := tx.Exec(c.ctx(), `UPDATE stations SET source_password_hash = $2 WHERE id = $1`, s.ID, hash)
		return nil, err
	})
	if err != nil {
		return err
	}
	return c.json(out)
}

type mountInput struct {
	Name          string  `json:"name"`
	Alias         string  `json:"alias"`
	MaxListeners  int     `json:"max_listeners"`
	FallbackMount string  `json:"fallback_mount"`
	UseFile       bool    `json:"use_backup_file"`
	FallbackTitle string  `json:"fallback_title"`
	Hold          float32 `json:"hold_seconds"`
	GiveUp        float32 `json:"give_up_seconds"`
}

func (c *call) mountCreate() error {
	in := mountInput{UseFile: true, Hold: 5, GiveUp: 30}
	if err := c.read(&in); err != nil {
		return err
	}
	err := c.change("mount_created", func(tx pgx.Tx, s *station) (any, error) {
		if err := s.radio(); err != nil {
			return nil, err
		}
		if len(s.Mounts) >= s.Quotas.MaxMounts {
			return nil, fail(http.StatusConflict, "mount_quota", "the station has used up its mounts")
		}
		_, err := tx.Exec(c.ctx(), `INSERT INTO mounts (station_id, name, position, alias, max_listeners, fallback_mount, use_fallback_file, fallback_title, hold_seconds, give_up_seconds)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)`, s.ID, in.Name, len(s.Mounts), in.Alias, in.MaxListeners, in.FallbackMount, in.UseFile, in.FallbackTitle, in.Hold, in.GiveUp)
		return in, err
	})
	if err != nil {
		return err
	}
	c.W.WriteHeader(http.StatusCreated)
	return c.json(map[string]string{"name": in.Name})
}

func (c *call) mountUpdate() error {
	var in mountInput
	if err := c.read(&in); err != nil {
		return err
	}
	name := c.R.PathValue("mount")
	err := c.change("mount_updated", func(tx pgx.Tx, s *station) (any, error) {
		t, err := tx.Exec(c.ctx(), `UPDATE mounts SET alias = $3, max_listeners = $4, fallback_mount = $5, use_fallback_file = $6, fallback_title = $7, hold_seconds = $8, give_up_seconds = $9
			WHERE station_id = $1 AND name = $2`, s.ID, name, in.Alias, in.MaxListeners, in.FallbackMount, in.UseFile, in.FallbackTitle, in.Hold, in.GiveUp)
		if err == nil && t.RowsAffected() == 0 {
			err = errNotFound
		}
		in.Name = name
		return in, err
	})
	if err != nil {
		return err
	}
	return c.done()
}

func (c *call) mountDelete() error {
	name := c.R.PathValue("mount")
	err := c.change("mount_deleted", func(tx pgx.Tx, s *station) (any, error) {
		if len(s.Mounts) == 1 {
			return nil, fail(http.StatusConflict, "last_mount", "a station needs at least one mount")
		}
		t, err := tx.Exec(c.ctx(), `DELETE FROM mounts WHERE station_id = $1 AND name = $2`, s.ID, name)
		if err == nil && t.RowsAffected() == 0 {
			err = errNotFound
		}
		if err == nil {
			_, err = tx.Exec(c.ctx(), `UPDATE mounts SET fallback_mount = '' WHERE station_id = $1 AND fallback_mount = $2`, s.ID, name)
		}
		if err == nil {
			_, err = tx.Exec(c.ctx(), `UPDATE stations SET player_mount = '' WHERE id = $1 AND player_mount = $2`, s.ID, name)
		}
		return map[string]string{"mount": name}, err
	})
	if err != nil {
		return err
	}
	return c.done()
}

func (c *call) sourceKick() error {
	s, err := c.station(c.S.db)
	if err != nil {
		return err
	}
	m := c.R.PathValue("mount")
	if !config.ValidMountName(m) {
		return errNotFound
	}
	server := c.S.engine
	if s.Kind == config.KindVideo {
		if server = c.S.video; server == nil {
			return errNotFound
		}
	}
	if err := server.do(c.ctx(), "DELETE", "/v1/sources/"+s.ID+"/"+m, nil, nil); err != nil {
		return err
	}
	if err := c.audit(c.S.db, "source_disconnected", s.ID, map[string]string{"mount": m}); err != nil {
		return err
	}
	return c.done()
}

// listenerList shows full addresses only to administrators who ask for them,
// and records that they did.
func (c *call) listenerList() error {
	s, err := c.station(c.S.db)
	if err != nil {
		return err
	}
	list, err := c.S.listeners(c.ctx(), s.ID)
	if err != nil {
		return err
	}
	withIP := c.R.URL.Query().Get("ip") == "1"
	if withIP {
		if !c.User.admin() {
			return errForbidden
		}
		if err := c.audit(c.S.db, "listener_ips_viewed", s.ID, map[string]int{"count": len(list)}); err != nil {
			return err
		}
	}
	for i := range list {
		l := &list[i]
		if !withIP {
			l.IP, l.Agent = "", ""
		}
	}
	slices.SortFunc(list, func(a, b engineListener) int { return b.Since.Compare(a.Since) })
	return c.json(append([]engineListener{}, list...))
}

func (c *call) listenerKick() error {
	s, err := c.station(c.S.db)
	if err != nil {
		return err
	}
	id := c.R.PathValue("listener")
	if len(id) != 24 || strings.Trim(id, "0123456789abcdef") != "" {
		return errNotFound
	}
	if err := c.S.kick(c.ctx(), "/v1/listeners/"+s.ID+"/"+id); err != nil {
		return err
	}
	if err := c.audit(c.S.db, "listener_disconnected", s.ID, nil); err != nil {
		return err
	}
	return c.done()
}

// profile is a file for rootStation Studio and similar encoders. It never
// contains the password.
func (c *call) profile() error {
	s, err := c.station(c.S.db)
	if err != nil {
		return err
	}
	set, err := c.S.settings(c.ctx())
	if err != nil {
		return err
	}
	name := c.R.URL.Query().Get("mount")
	i := slices.IndexFunc(s.Mounts, func(m stationMount) bool { return m.Name == name || name == "" })
	if i < 0 {
		return errNotFound
	}
	m, conn := s.Mounts[i], connectionInfo(set)
	alias := m.AutoAlias
	if m.Alias != "" {
		alias = m.Alias
	}
	c.W.Header().Set("Content-Disposition", `attachment; filename="`+s.ID+"-"+m.Name+`.rsprofile.json"`)
	return c.json(map[string]any{
		"type": "rootstation-connection-profile", "version": 1, "station": s.ID, "name": s.Name, "protocol": "icecast",
		"host": conn.Host, "port": conn.Port, "tls": conn.TLS, "mount": "/" + s.ID + "/" + m.Name, "mount_alias": "/" + alias,
		"username": "source", "formats": []string{"audio/mpeg", "audio/aac", "audio/ogg", "audio/flac"}, "max_bitrate_kbps": s.Quotas.MaxBitrateKbps,
		"metadata": "icecast", "now_playing_url": conn.PublicURL + "/" + s.ID + "/nowplaying.json",
	})
}

func (c *call) overview() error {
	list, err := c.visible()
	if err != nil {
		return err
	}
	out := map[string]any{"stations": append([]*station{}, list...)}
	live := c.S.live.Load()
	out["engine_online"] = live != nil && c.S.liveErr.Load() == nil
	if c.User.admin() && live != nil {
		out["engine"] = map[string]any{"version": live.Version, "started": live.Started, "listeners": live.Listeners + c.S.edgeListeners(), "memory_bytes": live.Memory,
			"events_dropped": live.EventsDropped, "event_write_failures": live.WriteFailures}
	}
	if v := c.S.videoStatus(); c.User.admin() && v != nil {
		out["video"] = map[string]any{"version": v.Version, "started": v.Started, "listeners": v.Listeners, "memory_bytes": v.Memory, "mbps": v.Mbps}
	}
	out["video_ready"] = c.S.videoReady() == nil
	return c.json(out)
}

// system reports problems an administrator should know about.
func (c *call) system() error {
	out := map[string]any{"certificates": []any{}, "engine_error": c.S.liveErr.Load(), "sync_error": c.S.syncErr.Load(), "server_id": c.S.cfg.ServerID, "version": c.S.cfg.Version}
	out["stats_enabled"], out["stats_error"], out["geo_error"] = c.S.stats != nil, c.S.statsErr.Load(), c.S.geoErr.Load()
	if st := c.S.live.Load(); st != nil {
		out["engine_version"] = st.Version
		out["geo_built"], out["access_backlog_bytes"], out["stats_backlog_bytes"] = st.GeoBuilt, st.AccessBacklog, st.StatsBacklog
		out["events_dropped"], out["event_write_failures"] = st.EventsDropped, st.WriteFailures
		out["video_port_error"] = st.VideoError
	}
	if out["video_installed"] = c.S.video != nil; c.S.video != nil {
		out["video_error"] = c.S.videoErr.Load()
		if st := c.S.videoLive.Load(); st != nil {
			out["video_version"] = st.Version
			if e := c.S.live.Load(); e != nil { // the page shows the sum
				out["access_backlog_bytes"], out["stats_backlog_bytes"] = e.AccessBacklog+st.AccessBacklog, e.StatsBacklog+st.StatsBacklog
				out["events_dropped"], out["event_write_failures"] = e.EventsDropped+st.EventsDropped, e.WriteFailures+st.WriteFailures
			}
		}
	}
	out["archive_installed"], out["archive_warnings"] = c.S.cfg.ArchiveURL != "", []string{}
	if w := c.S.archiveWarn.Load(); w != nil {
		out["archive_warnings"] = *w
	}
	var job struct {
		At     time.Time `json:"at"`
		OK     bool      `json:"ok"`
		Detail string    `json:"detail"`
	}
	if err := c.S.db.QueryRow(c.ctx(), `SELECT at, ok, detail FROM job_results WHERE job = 'retention'`).Scan(&job.At, &job.OK, &job.Detail); err == nil {
		out["retention"] = job
	}
	if u, err := c.S.engineUpdate(c.ctx()); err == nil {
		out["engine_update"] = u
	}
	certs, err := c.S.certificates(c.ctx())
	if err == nil {
		out["certificates"] = certs
	} else if ee := (*engineError)(nil); !errors.As(err, &ee) {
		out["engine_error"] = err.Error()
	}
	return c.json(out)
}
