package panel

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"rootstation.com/broadcast-server/internal/archive"
	"rootstation.com/broadcast-server/internal/cluster"
)

// The archive of traffic records (law no. 5651) runs in its own container.
// The panel sends it settings and hands out packages; it cannot change records.

var errNoArchive = fail(http.StatusServiceUnavailable, "archive_off", "the 5651 archive service is not installed")

func (s *Server) archiveCall(ctx context.Context, method, path string, in any) (*http.Response, error) {
	if s.cfg.ArchiveURL == "" {
		return nil, errNoArchive
	}
	b, err := json.Marshal(in)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, method, s.cfg.ArchiveURL+path, bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+s.cfg.ArchiveToken)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		slog.Warn("archive service not reachable", "err", err)
		return nil, fail(http.StatusBadGateway, "archive", "the archive service cannot be reached")
	}
	if r.StatusCode != http.StatusOK {
		defer r.Body.Close()
		var e struct{ Error string }
		json.NewDecoder(io.LimitReader(r.Body, 64<<10)).Decode(&e)
		return nil, fail(http.StatusBadGateway, "archive", "archive: "+cmp.Or(e.Error, r.Status))
	}
	return r, nil
}

// archiveLoop keeps the settings of the archive equal to the database.
func (s *Server) archiveLoop(ctx context.Context) {
	t := time.NewTicker(30 * time.Second)
	defer t.Stop()
	for {
		s.syncArchive(ctx)
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.archiveNow:
		}
	}
}

func (s *Server) syncArchive(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	set, err := s.settings(ctx)
	if err != nil {
		return
	}
	l := set.Law5651
	warn := []string{}
	defer func() { s.archiveWarn.Store(&warn) }()
	if s.cfg.ArchiveURL == "" {
		if l.Enabled {
			warn = append(warn, "archive_missing") // the engine keeps the records meanwhile
		}
		return
	}
	pw, err := s.box.open(l.TSAPassword)
	if err != nil {
		slog.Error("password of the timestamp service unreadable", "err", err)
	}
	in := archive.Settings{Enabled: l.Enabled, RetentionDays: l.RetentionDays, TSAURL: l.TSAURL, TSAUser: l.TSAUser, TSAPassword: pw}
	for _, x := range s.edgeList() {
		p := x.peer
		p.Token = cluster.ArchiveToken(p.Token) // opens nothing but the traffic records
		in.Edges = append(in.Edges, archive.Edge{ID: x.ID, Peer: p})
	}
	r, err := s.archiveCall(ctx, "PUT", "/settings", in)
	if err == nil {
		r.Body.Close()
		known, werr := s.archiveWitness(ctx) // read first: the archive goes on meanwhile
		var st *archive.Status
		if st, err = s.archiveStatus(ctx); err == nil {
			warn = append(warn, st.Warnings...)
			if werr == nil && !slices.Contains(warn, "file_missing") && slices.ContainsFunc(compareWitness(known, listed(st), time.Now()), func(r archive.Result) bool { return len(r.Problems) > 0 }) {
				warn = append(warn, "file_missing")
			}
			if err := s.witnessArchive(ctx, st); err != nil && ctx.Err() == nil {
				slog.Error("note about the 5651 files not written", "err", err)
			}
		}
	}
	if err != nil && l.Enabled {
		warn = append(warn, "archive_unreachable")
	}
}

// witnessArchive notes what exists in the archive. Its host could delete a
// file or replace it together with its manifest; the panel would then notice.
func (s *Server) witnessArchive(ctx context.Context, st *archive.Status) error {
	b := &pgx.Batch{}
	for _, f := range st.Files {
		b.Queue(`INSERT INTO archive_witness (file, manifest_sha256, records, closed_at) VALUES ($1, $2, $3, $4)
			ON CONFLICT (file) DO UPDATE SET manifest_sha256 = excluded.manifest_sha256, records = greatest(archive_witness.records, excluded.records), closed_at = excluded.closed_at
			WHERE archive_witness.manifest_sha256 = ''`, f.File, f.Manifest, f.Records, f.Closed)
	}
	if st.OpenFile != "" {
		b.Queue(`INSERT INTO archive_witness (file, records) VALUES ($1, $2)
			ON CONFLICT (file) DO UPDATE SET records = greatest(archive_witness.records, excluded.records)`, st.OpenFile, st.OpenRecords)
	}
	return s.db.SendBatch(ctx, b).Close()
}

// witness is what the panel noted about a file of the archive.
type witness struct {
	File, Manifest string
	Records        int64
	Closed         *time.Time
}

func (s *Server) archiveWitness(ctx context.Context) ([]witness, error) {
	rows, err := s.db.Query(ctx, `SELECT file, manifest_sha256, records, closed_at FROM archive_witness ORDER BY file`)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[witness])
}

// compareWitness adds problems the archive itself cannot see. known must be
// read before res, because files grow and new ones begin at any time.
func compareWitness(known []witness, res []archive.Result, now time.Time) []archive.Result {
	for _, w := range known {
		i := slices.IndexFunc(res, func(r archive.Result) bool { return r.File == w.File })
		if i < 0 {
			if w.Closed == nil || now.Sub(*w.Closed) < archive.MinRetention {
				res = append(res, archive.Result{File: w.File, Records: w.Records, Problems: []string{"the file has disappeared from the archive before its time"}})
			}
			continue
		}
		r := &res[i]
		if w.Manifest != "" && r.Manifest != w.Manifest {
			r.Problems = append(r.Problems, "the file and its manifest are not the ones that were closed")
		}
		if r.Records < w.Records {
			r.Problems = append(r.Problems, fmt.Sprintf("the file has %d records, it had %d before", r.Records, w.Records))
		}
	}
	return res
}

// listed is what the archive says about its files without reading them.
func listed(st *archive.Status) (res []archive.Result) {
	for _, f := range st.Files {
		res = append(res, archive.Result{File: f.File, Manifest: f.Manifest, Records: f.Records})
	}
	if st.OpenFile != "" {
		res = append(res, archive.Result{File: st.OpenFile, Records: st.OpenRecords, Open: true})
	}
	return res
}

func (s *Server) archiveStatus(ctx context.Context) (*archive.Status, error) {
	r, err := s.archiveCall(ctx, "GET", "/status", nil)
	if err != nil {
		return nil, err
	}
	defer r.Body.Close()
	st := &archive.Status{}
	return st, json.NewDecoder(r.Body).Decode(st)
}

func (c *call) archiveStatus() error {
	st, err := c.S.archiveStatus(c.ctx())
	if err != nil {
		return err
	}
	return c.json(st)
}

func (c *call) archiveVerify() error {
	known, err := c.S.archiveWitness(c.ctx())
	if err != nil {
		return err
	}
	r, err := c.S.archiveCall(c.ctx(), "POST", "/verify", nil)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	var res []archive.Result
	if err := json.NewDecoder(r.Body).Decode(&res); err != nil {
		return err
	}
	res = compareWitness(known, res, time.Now())
	bad := 0
	for _, x := range res {
		if len(x.Problems) > 0 {
			bad++
		}
	}
	if err := c.audit(c.S.db, "archive_verified", "", map[string]any{"files": len(res), "with_problems": bad}); err != nil {
		return err
	}
	return c.json(res)
}

// archiveExport needs an administrator with two-factor sign-in, a fresh code
// and a reason. API keys are not accepted. The audit entry is written first.
func (c *call) archiveExport() error {
	var in struct {
		From   time.Time `json:"from"`
		To     time.Time `json:"to"`
		IP     string    `json:"ip"`
		Reason string    `json:"reason"`
		Code   string    `json:"code"`
	}
	if err := c.read(&in); err != nil {
		return err
	}
	if c.Key {
		return errForbidden
	}
	if !c.User.TOTP {
		return fail(http.StatusForbidden, "totp_needed", "turn on two-factor sign-in for your account first")
	}
	if utf8.RuneCountInString(in.Reason) < 5 {
		return fail(http.StatusBadRequest, "reason", "give a reason for this access")
	}
	if in.From.IsZero() || !in.To.After(in.From) {
		return invalid("choose a time range")
	}
	if in.IP != "" {
		p, err := parsePrefix(in.IP)
		if err != nil {
			return invalid("invalid address: %v", err)
		}
		if in.IP = p.String(); p.IsSingleIP() {
			in.IP = p.Addr().String()
		}
	}
	ok, err := c.checkSecondFactor(c.User, in.Code)
	if err != nil {
		return err
	}
	if !ok {
		return fail(http.StatusForbidden, "totp_wrong", "wrong code")
	}
	q := archive.Query{From: in.From, To: in.To, IP: in.IP}
	if err := c.audit(c.S.db, "archive_exported", in.IP, map[string]any{"from": in.From.UTC(), "to": in.To.UTC(), "ip": in.IP, "reason": in.Reason}); err != nil {
		return err
	}
	r, err := c.S.archiveCall(c.ctx(), "POST", "/export", q)
	if err != nil {
		return err
	}
	defer r.Body.Close()
	h := c.W.Header()
	h.Set("Content-Type", "application/zip")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Records", r.Header.Get("X-Records"))
	h.Set("Content-Disposition", fmt.Sprintf(`attachment; filename="5651-%s.zip"`, time.Now().UTC().Format("20060102-150405")))
	_, err = io.Copy(c.W, r.Body)
	if err != nil {
		panic(http.ErrAbortHandler) // the browser must not take it for complete
	}
	return nil
}
