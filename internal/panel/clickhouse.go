package panel

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// clickhouse is a small client for the HTTP interface.
type clickhouse struct {
	base       string
	user, pass string
	db         string
	http       *http.Client
}

func newClickhouse(raw string) (*clickhouse, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("CLICKHOUSE_URL is not a valid address") // never print it, it holds a password
	}
	c := &clickhouse{base: u.Scheme + "://" + u.Host, db: strings.Trim(u.Path, "/"), http: &http.Client{Timeout: 2 * time.Minute}}
	if c.db == "" {
		c.db = "default"
	}
	c.user = u.User.Username()
	c.pass, _ = u.User.Password()
	return c, nil
}

type clickhouseError struct {
	status int
	msg    string
}

func (e *clickhouseError) Error() string { return "statistics database: " + e.msg }

type params map[string]any

// run executes sql. Parameters appear in it as {name:Type}. Settings are passed as "set:name".
func (c *clickhouse) run(ctx context.Context, sql string, p params, body io.Reader) (io.ReadCloser, error) {
	q := url.Values{"database": {c.db}, "date_time_input_format": {"best_effort"}, "query": {sql},
		"wait_end_of_query": {"1"}} // errors then arrive as an HTTP status
	for k, v := range p {
		if name, ok := strings.CutPrefix(k, "set:"); ok {
			q.Set(name, fmt.Sprint(v))
			continue
		}
		if t, ok := v.(time.Time); ok {
			v = t.UTC().Format("2006-01-02 15:04:05")
		}
		q.Set("param_"+k, strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`).Replace(fmt.Sprint(v)))
	}
	req, err := http.NewRequestWithContext(ctx, "POST", c.base+"/?"+q.Encode(), body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("X-ClickHouse-User", c.user)
	req.Header.Set("X-ClickHouse-Key", c.pass)
	r, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("statistics database: %w", err)
	}
	if r.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(io.LimitReader(r.Body, 500))
		r.Body.Close()
		return nil, &clickhouseError{r.StatusCode, string(bytes.TrimSpace(b))}
	}
	return r.Body, nil
}

func (c *clickhouse) exec(ctx context.Context, sql string, p params) error {
	r, err := c.run(ctx, sql, p, nil)
	if err == nil {
		io.Copy(io.Discard, r)
		r.Close()
	}
	return err
}

// insert sends JSON lines. A repeated token is ignored by the server.
func (c *clickhouse) insert(ctx context.Context, table, token string, lines []byte) error {
	if len(lines) == 0 {
		return nil
	}
	r, err := c.run(ctx, "INSERT INTO "+table+" FORMAT JSONEachRow", params{"set:insert_deduplication_token": token, "set:insert_deduplicate": 1}, bytes.NewReader(lines))
	if err == nil {
		r.Close()
	}
	return err
}

// insertLenient stores lines one half at a time when the database refuses
// their content, so that a bad record does not stop all later ones. Every part
// has its own token, so repeating the call adds nothing twice.
func (c *clickhouse) insertLenient(ctx context.Context, table, token string, lines [][]byte) (lost int, err error) {
	err = c.insert(ctx, table, token, bytes.Join(lines, nil))
	var ce *clickhouseError
	if err == nil || !errors.As(err, &ce) || ce.status != http.StatusBadRequest {
		return 0, err
	}
	if len(lines) == 1 {
		return 1, nil
	}
	n := len(lines) / 2
	a, err := c.insertLenient(ctx, table, token+"/a", lines[:n])
	if err != nil {
		return a, err
	}
	b, err := c.insertLenient(ctx, table, token+"/b", lines[n:])
	return a + b, err
}

// query decodes every row into a T.
func query[T any](ctx context.Context, c *clickhouse, sql string, p params) ([]T, error) {
	if p == nil {
		p = params{}
	}
	p["set:output_format_json_quote_64bit_integers"] = 0
	p["set:date_time_output_format"] = "iso"
	r, err := c.run(ctx, sql+" FORMAT JSONEachRow", p, nil)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	out := []T{}
	d := json.NewDecoder(r)
	for {
		var v T
		if err := d.Decode(&v); err == io.EOF {
			return out, nil
		} else if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
}

// The access log is the only table with IP addresses. Statistics never refer to it.
var clickhouseTables = []string{
	`CREATE TABLE IF NOT EXISTS sessions (
		server_id LowCardinality(String), station LowCardinality(String), mount LowCardinality(String), kind LowCardinality(String),
		start DateTime('UTC'), end DateTime('UTC'), seconds UInt32, bytes UInt64,
		country LowCardinality(String), city LowCardinality(String), asn UInt32, as_org LowCardinality(String),
		player LowCardinality(String), device LowCardinality(String), reason LowCardinality(String)
	) ENGINE = MergeTree PARTITION BY toDate(end) ORDER BY (station, end) SETTINGS non_replicated_deduplication_window = 1000`,
	`CREATE TABLE IF NOT EXISTS minutes (
		server_id LowCardinality(String), at DateTime('UTC'), station LowCardinality(String), mount LowCardinality(String),
		listeners UInt32, peak UInt32, hls UInt32, state LowCardinality(String)
	) ENGINE = MergeTree PARTITION BY toYYYYMM(at) ORDER BY (station, at) TTL at + INTERVAL 2 YEAR SETTINGS non_replicated_deduplication_window = 1000`,
	`CREATE TABLE IF NOT EXISTS songs (
		server_id LowCardinality(String), station LowCardinality(String), mount LowCardinality(String), title String,
		start DateTime('UTC'), end DateTime('UTC'), listeners_start UInt32, listeners_end UInt32, joined UInt32, left UInt32
	) ENGINE = MergeTree PARTITION BY toYYYYMM(end) ORDER BY (station, end) SETTINGS non_replicated_deduplication_window = 1000`,
	`CREATE TABLE IF NOT EXISTS daily (
		date Date, station LowCardinality(String), dim LowCardinality(String), value String,
		sessions UInt64, seconds UInt64, bytes UInt64
	) ENGINE = SummingMergeTree PARTITION BY toYYYYMM(date) ORDER BY (station, dim, date, value) SETTINGS non_replicated_deduplication_window = 1000`,
	`CREATE TABLE IF NOT EXISTS access_log (
		server_id LowCardinality(String), id String, service LowCardinality(String), src_ip IPv6, src_port UInt16, dst_ip IPv6, dst_port UInt16,
		start DateTime64(3, 'UTC'), end DateTime64(3, 'UTC'), bytes_sent UInt64, bytes_received UInt64, account String,
		method LowCardinality(String), url String, status UInt16, station LowCardinality(String), mount LowCardinality(String), reason LowCardinality(String)
	) ENGINE = MergeTree PARTITION BY toDate(end) ORDER BY (src_ip, end) SETTINGS non_replicated_deduplication_window = 1000`,
}

func (c *clickhouse) migrate(ctx context.Context) error {
	for _, t := range clickhouseTables {
		if err := c.exec(ctx, t, nil); err != nil {
			return err
		}
	}
	return nil
}
