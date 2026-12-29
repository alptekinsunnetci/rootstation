package panel

import (
	"cmp"
	"context"
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"rootstation.com/broadcast-server/internal/config"
)

const geoCredit = "This product includes GeoLite Data created by MaxMind, available from https://www.maxmind.com"

type group struct {
	Value    string `json:"value"`
	Sessions int64  `json:"sessions"`
	Seconds  int64  `json:"seconds"`
	Bytes    int64  `json:"bytes"`
}

type dayRow struct {
	Date     string `json:"date"`
	Sessions int64  `json:"sessions"`
	Seconds  int64  `json:"seconds"`
	Bytes    int64  `json:"bytes"`
}

type report struct {
	Station  string             `json:"station,omitempty"`
	Name     string             `json:"name"`
	From     string             `json:"from"`
	To       string             `json:"to"`
	Timezone string             `json:"timezone"`
	Total    group              `json:"total"`
	Peak     int64              `json:"peak_listeners"`
	PeakAt   *time.Time         `json:"peak_at"`
	Days     []dayRow           `json:"days"`
	By       map[string][]group `json:"by"`
	MinGroup int                `json:"min_group"`
	Credit   string             `json:"credit"`
}

var errNoStats = fail(http.StatusServiceUnavailable, "no_stats", "statistics are not available right now")

// period reads from and to (inclusive dates) in the configured time zone.
func (c *call) period(set *settings) (from, to time.Time, err error) {
	loc, err := time.LoadLocation(set.General.Timezone)
	if err != nil {
		return from, to, err
	}
	now := time.Now().In(loc)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	from, to = today.AddDate(0, 0, -29), today
	q := c.R.URL.Query()
	for k, p := range map[string]*time.Time{"from": &from, "to": &to} {
		if v := q.Get(k); v != "" {
			if *p, err = time.ParseInLocation(time.DateOnly, v, loc); err != nil {
				return from, to, invalid("%s must look like 2026-12-31", k)
			}
		}
	}
	if to.Before(from) || to.Sub(from) > 800*24*time.Hour {
		return from, to, invalid("the period is empty or too long")
	}
	return from, to, nil
}

// buildReport adds detailed sessions and older daily totals. A day is in only
// one of the two tables, because retention moves whole days.
func (s *Server) buildReport(ctx context.Context, stationID string, from, to time.Time, set *settings) (*report, error) {
	if s.stats == nil {
		return nil, errNoStats
	}
	s.rollMu.RLock()
	defer s.rollMu.RUnlock()
	var busy bool // after a failure a day may be in the totals and the details
	if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM rollups)`).Scan(&busy); err != nil {
		return nil, err
	} else if busy {
		return nil, errNoStats
	}
	r := &report{Station: stationID, From: from.Format(time.DateOnly), To: to.Format(time.DateOnly), Timezone: set.General.Timezone,
		Days: []dayRow{}, By: map[string][]group{}, MinGroup: set.Retention.MinGroup, Credit: geoCredit}
	p := func(dim string) params {
		return params{"st": stationID, "f": r.From, "t": r.To, "tz": r.Timezone, "dim": dim}
	}
	const where = `({st:String} = '' OR station = {st:String})`
	source := func(expr string) string {
		return `(SELECT toDate(end, {tz:String}) AS date, station, ` + expr + ` AS value, 1 AS n, seconds, bytes FROM sessions
			WHERE ` + where + ` AND toDate(end, {tz:String}) BETWEEN toDate({f:String}) AND toDate({t:String})
			UNION ALL SELECT date, station, value, sessions AS n, seconds, bytes FROM daily
			WHERE ` + where + ` AND dim = {dim:String} AND date BETWEEN toDate({f:String}) AND toDate({t:String}))`
	}
	var err error
	if r.Days, err = query[dayRow](ctx, s.stats, `SELECT toString(date) AS date, sum(n) AS sessions, sum(seconds) AS seconds, sum(bytes) AS bytes FROM `+source("''")+` GROUP BY date ORDER BY date`, p("total")); err != nil {
		return nil, err
	}
	for _, d := range r.Days {
		r.Total.Sessions += d.Sessions
		r.Total.Seconds += d.Seconds
		r.Total.Bytes += d.Bytes
	}
	dims := dimensions[1:]
	for _, d := range dims {
		g, err := query[group](ctx, s.stats, `SELECT value, sum(n) AS sessions, sum(seconds) AS seconds, sum(bytes) AS bytes FROM `+source(d.expr)+` GROUP BY value ORDER BY seconds DESC, value`, p(d.name))
		if err != nil {
			return nil, err
		}
		if d.name != "mount" && d.name != "kind" { // these say nothing about a person
			limit := 50
			if d.name == "country" { // the map shows them all
				limit = 300
			}
			g = foldSmall(g, int64(r.MinGroup), limit)
		}
		r.By[d.name] = g
	}
	if stationID == "" {
		if r.By["station"], err = query[group](ctx, s.stats, `SELECT station AS value, sum(n) AS sessions, sum(seconds) AS seconds, sum(bytes) AS bytes FROM `+source("''")+` GROUP BY station ORDER BY seconds DESC`, p("total")); err != nil {
			return nil, err
		}
	}
	type peak struct {
		At time.Time `json:"at"`
		N  int64     `json:"n"`
	}
	pk, err := query[peak](ctx, s.stats, `SELECT at, sum(peak) AS n FROM minutes WHERE `+where+` AND toDate(at, {tz:String}) BETWEEN toDate({f:String}) AND toDate({t:String}) GROUP BY at ORDER BY n DESC, at LIMIT 1`, p(""))
	if err != nil {
		return nil, err
	}
	if len(pk) > 0 {
		r.Peak, r.PeakAt = pk[0].N, &pk[0].At
	}
	return r, nil
}

// foldSmall hides groups that are too small to be anonymous and limits the
// list to the largest ones.
func foldSmall(in []group, min int64, limit int) []group {
	other := group{Value: otherGroup}
	out := []group{}
	for _, g := range in {
		if g.Value == otherGroup || g.Sessions < min || len(out) >= limit {
			other.Sessions += g.Sessions
			other.Seconds += g.Seconds
			other.Bytes += g.Bytes
			continue
		}
		out = append(out, g)
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Seconds > out[j].Seconds })
	if other.Sessions > 0 {
		out = append(out, other)
	}
	return out
}

func (c *call) reportStation() error {
	s, err := c.station(c.S.db)
	if err != nil {
		return err
	}
	return c.sendReport(s.ID, s.Name, s.Kind == config.KindVideo)
}

func (c *call) reportServer() error { return c.sendReport("", "", false) }

type nowGroup struct {
	Value     string `json:"value"`
	Listeners int    `json:"listeners"`
}

type nowReport struct {
	At        time.Time  `json:"at"`
	Listeners int        `json:"listeners"`
	Countries []nowGroup `json:"countries"`
	Cities    []nowGroup `json:"cities"`
}

func (c *call) reportStationNow() error {
	s, err := c.station(c.S.db)
	if err != nil {
		return err
	}
	return c.sendNow(s.ID)
}

func (c *call) reportServerNow() error { return c.sendNow("") }

// sendNow counts the connected listeners by place. Small groups keep their
// name: whoever may ask sees the same in the list of the listeners.
func (c *call) sendNow(station string) error {
	list, err := c.S.listeners(c.ctx(), station)
	if err != nil {
		return err
	}
	countries, cities := map[string]int{}, map[string]int{}
	for _, l := range list {
		countries[l.Country]++
		if l.City == "" {
			cities[""]++
		} else {
			cities[l.City+", "+l.Country]++
		}
	}
	groups := func(m map[string]int) []nowGroup {
		out := []nowGroup{}
		for v, n := range m {
			out = append(out, nowGroup{v, n})
		}
		slices.SortFunc(out, func(a, b nowGroup) int { return cmp.Or(b.Listeners-a.Listeners, strings.Compare(a.Value, b.Value)) })
		return out
	}
	return c.json(nowReport{time.Now().UTC(), len(list), groups(countries), groups(cities)})
}

func (c *call) sendReport(id, name string, video bool) error {
	set, err := c.S.settings(c.ctx())
	if err != nil {
		return err
	}
	from, to, err := c.period(set)
	if err != nil {
		return err
	}
	r, err := c.S.buildReport(c.ctx(), id, from, to, set)
	if err != nil {
		return err
	}
	t := reportLanguages[c.R.URL.Query().Get("lang")]
	if t == nil {
		t = reportLanguages["tr"]
	}
	if video {
		x := *t
		x.title, x.duration, x.peak = t.video[0], t.video[1], t.video[2]
		t = &x
	}
	if r.Name = name; id == "" {
		r.Name = t.allStations
	}
	file := func(ext, mime string) {
		n := id
		if n == "" {
			n = strings.ReplaceAll(strings.ToLower(reportLanguages["en"].allStations), " ", "-")
		}
		c.W.Header().Set("Content-Type", mime)
		c.W.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s_%s_%s.%s"`, n, r.From, r.To, ext))
	}
	switch c.R.URL.Query().Get("format") {
	case "csv":
		file("csv", "text/csv; charset=utf-8")
		return writeCSV(c.W, r, t)
	case "pdf":
		b, err := renderPDF(r, t)
		if err != nil {
			return err
		}
		file("pdf", "application/pdf")
		_, err = c.W.Write(b)
		return err
	}
	return c.json(r)
}

// reportTexts are the words in files. The first is used for unknown languages.
type reportTexts struct {
	allStations, title, sessions, duration, average, peak, traffic, hours, hour, minutes, day, total, source string
	unknown, other, note                                                                                     string
	dims                                                                                                     map[string]string
	columns                                                                                                  []string  // of the CSV file
	video                                                                                                    [3]string // title, duration and peak of a video station
}

var reportDims = []string{"station", "mount", "country", "city", "asn", "player", "device", "kind"}

var reportLanguages = map[string]*reportTexts{
	"tr": {
		allStations: "Tüm istasyonlar", title: "Dinleyici raporu", sessions: "Oturum", duration: "Dinleme süresi", average: "Ortalama süre", peak: "En yüksek dinleyici",
		traffic: "Trafik", hours: "saat", hour: "Saat", minutes: "dk", day: "Gün", total: "Toplam", source: "Kaynak", unknown: "Bilinmiyor", other: "Diğer",
		note: "%d oturumdan küçük gruplar “%s” altında toplanır. Şehir bilgisi yaklaşıktır. Sayılar oturum sayısıdır, kişi sayısı değildir.",
		dims: map[string]string{"station": "İstasyon", "mount": "Yayın noktası", "country": "Ülke", "city": "Şehir (yaklaşık)", "asn": "İnternet sağlayıcı (ASN)",
			"player": "Player", "device": "Cihaz", "kind": "Bağlantı türü"},
		columns: []string{"bolum", "deger", "oturum", "dinleme_saniye", "bayt"},
		video:   [3]string{"İzleyici raporu", "İzleme süresi", "En yüksek izleyici"},
	},
	"en": {
		allStations: "All stations", title: "Listener report", sessions: "Sessions", duration: "Listening time", average: "Average duration", peak: "Most listeners",
		traffic: "Traffic", hours: "hours", hour: "Hours", minutes: "min", day: "Day", total: "Total", source: "Source", unknown: "Unknown", other: "Other",
		note: "Groups with fewer than %d sessions are counted under “%s”. Cities are approximate. The numbers are sessions, not persons.",
		dims: map[string]string{"station": "Station", "mount": "Mount", "country": "Country", "city": "City (approximate)", "asn": "Internet provider (ASN)",
			"player": "Player", "device": "Device", "kind": "Connection"},
		columns: []string{"section", "value", "sessions", "listening_seconds", "bytes"},
		video:   [3]string{"Viewer report", "Viewing time", "Most viewers"},
	},
}

// value returns the name of a group for people.
func (t *reportTexts) value(v string) string {
	switch v {
	case "":
		return t.unknown
	case otherGroup:
		return t.other
	}
	return v
}

func writeCSV(w io.Writer, r *report, t *reportTexts) error {
	io.WriteString(w, "\ufeff") // lets Excel read UTF-8
	c := csv.NewWriter(w)
	num := func(n int64) string { return strconv.FormatInt(n, 10) }
	rows := func(section string, g []group) {
		for _, x := range g {
			v := t.value(x.Value)
			// A leading = + - @ would run as a formula in spreadsheets.
			if v[0] == '=' || v[0] == '+' || v[0] == '-' || v[0] == '@' {
				v = "'" + v
			}
			c.Write([]string{section, v, num(x.Sessions), num(x.Seconds), num(x.Bytes)})
		}
	}
	c.Write(t.columns)
	all := r.Total
	all.Value = r.From + " / " + r.To
	rows(t.total, []group{all})
	for _, d := range r.Days {
		rows(t.day, []group{{d.Date, d.Sessions, d.Seconds, d.Bytes}})
	}
	for _, d := range reportDims {
		rows(t.dims[d], r.By[d])
	}
	c.Write([]string{t.source, r.Credit, "", "", ""})
	c.Flush()
	return c.Error()
}

type point struct {
	At        time.Time `json:"at"`
	Listeners float64   `json:"listeners"`
	Peak      int64     `json:"peak"`
}

func (c *call) timeline() error {
	s, err := c.station(c.S.db)
	if err != nil {
		return err
	}
	if c.S.stats == nil {
		return errNoStats
	}
	hours, err := strconv.Atoi(c.R.URL.Query().Get("hours"))
	if err != nil || hours < 1 || hours > 24*31 {
		hours = 24
	}
	step := max(hours*60/288, 1) * 60 // at most about 288 points
	pts, err := query[point](c.ctx(), c.S.stats, `SELECT toStartOfInterval(at, toIntervalSecond({s:UInt32})) AS at, avg(n) AS listeners, max(p) AS peak FROM
		(SELECT at, sum(listeners) AS n, sum(peak) AS p FROM minutes WHERE station = {st:String} AND at > now() - toIntervalHour({h:UInt32}) GROUP BY at)
		GROUP BY at ORDER BY at`, params{"st": s.ID, "h": hours, "s": step})
	if err != nil {
		return err
	}
	return c.json(map[string]any{"step_seconds": step, "points": pts})
}

type songRow struct {
	Mount          string    `json:"mount"`
	Title          string    `json:"title"`
	Start          time.Time `json:"start"`
	End            time.Time `json:"end"`
	ListenersStart int       `json:"listeners_start"`
	ListenersEnd   int       `json:"listeners_end"`
	Joined         int       `json:"joined"`
	Left           int       `json:"left"`
}

func (c *call) songs() error {
	s, err := c.station(c.S.db)
	if err != nil {
		return err
	}
	if c.S.stats == nil {
		return errNoStats
	}
	set, err := c.S.settings(c.ctx())
	if err != nil {
		return err
	}
	from, to, err := c.period(set)
	if err != nil {
		return err
	}
	rows, err := query[songRow](c.ctx(), c.S.stats, `SELECT mount, title, start, end, listeners_start, listeners_end, joined, left FROM songs
		WHERE station = {st:String} AND toDate(end, {tz:String}) BETWEEN toDate({f:String}) AND toDate({t:String}) ORDER BY end DESC LIMIT 500`,
		params{"st": s.ID, "tz": set.General.Timezone, "f": from.Format(time.DateOnly), "t": to.Format(time.DateOnly)})
	if err != nil {
		return err
	}
	return c.json(rows)
}

type accessRow struct {
	Service  string    `json:"service"`
	SrcIP    string    `json:"src_ip"`
	SrcPort  int       `json:"src_port"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Sent     int64     `json:"bytes_sent"`
	Received int64     `json:"bytes_received"`
	Account  string    `json:"account"`
	Method   string    `json:"method"`
	URL      string    `json:"url"`
	Status   int       `json:"status"`
	Reason   string    `json:"reason"`
}

func (c *call) accessFilter() (where string, p params, detail map[string]any, err error) {
	q := c.R.URL.Query()
	pre, err := parsePrefix(q.Get("ip"))
	if err != nil {
		return "", nil, nil, invalid("enter an IP address or range")
	}
	from, to := time.Now().AddDate(-1, 0, 0), time.Now()
	for k, t := range map[string]*time.Time{"from": &from, "to": &to} {
		if v := q.Get(k); v != "" {
			if *t, err = time.Parse(time.RFC3339, v); err != nil {
				return "", nil, nil, invalid("%s must be an RFC 3339 time", k)
			}
		}
	}
	lo := pre.Addr().As16()
	hi := lo
	bits := pre.Bits()
	if pre.Addr().Is4() {
		bits += 96
	}
	for i := bits; i < 128; i++ {
		hi[i/8] |= 1 << (7 - i%8)
	}
	f := func(b [16]byte) string {
		s := ""
		for i := 0; i < 16; i += 2 {
			if i > 0 {
				s += ":"
			}
			s += fmt.Sprintf("%02x%02x", b[i], b[i+1])
		}
		return s
	}
	return `src_ip BETWEEN toIPv6({lo:String}) AND toIPv6({hi:String}) AND end >= {f:DateTime('UTC')} AND start <= {t:DateTime('UTC')}`,
		params{"lo": f(lo), "hi": f(hi), "f": from, "t": to},
		map[string]any{"ip": pre.String(), "from": from.UTC(), "to": to.UTC()}, nil
}

const maxAccessRows = 10000

type accessPage struct {
	Records   []accessRow `json:"records"`
	Truncated bool        `json:"truncated"` // there are older ones
}

// accessLog answers abuse reports and requests of data subjects. Every use is recorded.
func (c *call) accessLog() error {
	where, p, detail, err := c.accessFilter()
	if err != nil {
		return err
	}
	if c.S.stats == nil {
		return errNoStats
	}
	if err := c.audit(c.S.db, "access_log_viewed", detail["ip"].(string), detail); err != nil {
		return err
	}
	rows, err := query[accessRow](c.ctx(), c.S.stats, `SELECT service, src_ip, src_port, start, end, bytes_sent, bytes_received, account, method, url, status, reason
		FROM access_log WHERE `+where+` ORDER BY end DESC LIMIT `+strconv.Itoa(maxAccessRows+1), p)
	if err != nil {
		return err
	}
	out := accessPage{Truncated: len(rows) > maxAccessRows, Records: rows[:min(len(rows), maxAccessRows)]}
	for i := range rows {
		if ip, err := netip.ParseAddr(rows[i].SrcIP); err == nil {
			rows[i].SrcIP = ip.Unmap().String()
		}
	}
	if c.R.URL.Query().Get("format") == "json" {
		c.W.Header().Set("Content-Disposition", `attachment; filename="erisim-kayitlari.json"`)
	}
	return c.json(out)
}

// accessLogDelete removes the security records of a person. Statistics hold
// no address, and the 5651 archive must be kept for its legal period.
func (c *call) accessLogDelete() error {
	where, p, detail, err := c.accessFilter()
	if err != nil {
		return err
	}
	if c.S.stats == nil {
		return errNoStats
	}
	p["set:mutations_sync"] = 1
	if err := c.audit(c.S.db, "access_log_deleted", detail["ip"].(string), detail); err != nil {
		return err
	}
	if err := c.S.stats.exec(c.ctx(), `ALTER TABLE access_log DELETE WHERE `+where, p); err != nil {
		return err
	}
	return c.done()
}
