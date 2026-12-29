package archive

import (
	"archive/zip"
	"bytes"
	"crypto/x509"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"rootstation.com/broadcast-server/internal/events"
)

// Result is the outcome of checking one file.
type Result struct {
	File      string    `json:"file"`
	Records   int64     `json:"records"`
	SHA256    string    `json:"sha256,omitempty"`
	Manifest  string    `json:"manifest_sha256,omitempty"`
	Closed    time.Time `json:"closed,omitzero"`
	Open      bool      `json:"open,omitempty"`
	Stamp     *Stamp    `json:"stamp,omitempty"`
	Unstamped bool      `json:"unstamped,omitempty"` // intact, but no timestamp was obtained yet
	Late      bool      `json:"late,omitempty"`      // the timestamp proves only that the file existed long after it was closed
	Problems  []string  `json:"problems,omitempty"`
}

// lateStamp is how long after the day of a file its timestamp may be obtained
// without remark. A rewritten file could only get a late one.
const lateStamp = 72 * time.Hour

// MinRetention is the time for which the law wants the records kept.
const MinRetention = 365 * 24 * time.Hour

// Proven reports whether an independent and trusted service has confirmed
// the file soon after the events in it.
func (r *Result) Proven() bool {
	return len(r.Problems) == 0 && !r.Unstamped && !r.Late && r.Stamp != nil && r.Stamp.Trusted
}

// stamped measures from the day in the file's name and from the oldest event
// in it, never from the time of closing: whoever rewrites a file writes that
// time, too.
func (r *Result) stamped(s *Stamp, oldest time.Time) {
	day, _ := time.Parse(time.DateOnly, r.File[len(r.File)-len(time.DateOnly):])
	if !oldest.IsZero() && oldest.Before(day) {
		day = oldest
	}
	const longestDay = 36 * time.Hour // until midnight in the last time zone
	r.Stamp, r.Late = s, s.Time.Sub(day) > longestDay+lateStamp
}

// Verify checks every file: its content against the manifest, the manifest
// against the timestamp, and that no file is missing in between. It cannot
// know about files removed from the end; the panel remembers those.
func (s *Store) Verify(roots *x509.CertPool, now time.Time) ([]Result, error) {
	names, err := s.names()
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	writing, written := "", int64(0)
	if s.f != nil {
		writing, written = s.name, s.records
	}
	s.mu.Unlock()
	out := []Result{}
	var before []byte
	for i, n := range names {
		r := Result{File: n}
		bad := func(format string, a ...any) { r.Problems = append(r.Problems, fmt.Sprintf(format, a...)) }
		m, raw, err := s.manifest(n)
		if errors.Is(err, os.ErrNotExist) && i == len(names)-1 {
			r.Open, r.Records = true, written
			if n != writing { // checking from outside: the blocks authenticate themselves
				sum, err := s.read(n, nil)
				if err != nil && !errors.Is(err, errPartial) {
					bad("%v", err)
				}
				if sum != nil {
					r.Records = sum.records
				}
			}
			out = append(out, r)
			continue
		}
		if i > 0 && seq(n) != seq(names[i-1])+1 {
			bad("%d file(s) before this one are missing", seq(n)-seq(names[i-1])-1)
		}
		if errors.Is(err, os.ErrNotExist) {
			err = errors.New("missing; the file is damaged or its manifest was deleted")
		}
		if err != nil {
			bad("manifest: %v", err)
			before = nil
			out = append(out, r)
			continue
		}
		r.Records, r.SHA256, r.Closed, r.Manifest = m.Records, m.SHA256, m.Closed, hexSHA(raw)
		deleted := m.PreviousClosed // there may be a long time without records in between
		if deleted.IsZero() {
			deleted = m.Opened
		}
		if i == 0 && m.Previous != "" && now.Sub(deleted) < MinRetention {
			bad("older files were deleted before the end of the legal period")
		}
		if m.File != n {
			bad("the manifest belongs to %s", m.File)
		}
		if i > 0 && before != nil && m.Previous != hexSHA(before) {
			bad("the manifest of the file before this one was changed")
		}
		before = raw
		sum, err := s.read(n, nil)
		if err != nil {
			bad("records: %v", err)
			sum = &summary{}
		} else if sum.sha256 != m.SHA256 || sum.root != m.MerkleRoot || sum.records != m.Records {
			bad("the records do not match the manifest")
		}
		token, err := os.ReadFile(s.path(n, stampSuffix))
		if errors.Is(err, os.ErrNotExist) {
			r.Unstamped = true
		} else if err != nil {
			bad("timestamp: %v", err)
		} else if st, err := checkStamp(token, raw, roots); err != nil {
			bad("%v", err)
		} else {
			r.stamped(st, sum.oldest)
		}
		out = append(out, r)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.DeleteFunc(out, func(r Result) bool { return s.expired[r.File] }), nil // deleted meanwhile
}

// Query selects records for an official request.
type Query struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
	IP   string    `json:"ip"` // address or range; empty means all
}

const maxExport = 1_000_000

const (
	recordsFile = "kayitlar.jsonl"
	csvFile     = "kayitlar.csv"
	proofsFile  = "kanit.jsonl"
	readmeFile  = "OKUBENI.txt"
	daysDir     = "gunler/"
)

const readme = `rootStation Broadcast Server - 5651 trafik kaydı paketi

Sorgu: %s
Hazırlanma: %s
Kayıt sayısı: %d

kayitlar.csv    Eşleşen kayıtlar, tablo olarak. Saatler UTC'dir.
kayitlar.jsonl  Aynı kayıtlar, arşivde tutulduğu biçimde.
kanit.jsonl     Her kaydın günlük dosyaya ait olduğunu gösteren özet zinciri.
gunler/*.json   Günlük dosyaların bütünlük değerleri (SHA-256 ve özet ağacı kökü).
gunler/*.tsr    Bu değerler üzerine alınmış RFC 3161 zaman damgaları.

"open" kaydı bağlantının başladığını, "close" kaydı bittiğini gösterir. "close"
kaydı olmayan bağlantı paket hazırlanırken sürüyordu veya bitişi yazılamadı.

Paket yalnızca sorguyla eşleşen kayıtları içerir. Aynı günün diğer kayıtları
açıklanmaz; özet zinciri, eşleşen kayıtların damgalı dosyada bulunduğunu
bunlara gerek kalmadan gösterir.

Denetlemek için:
  docker run --rm -v "$PWD:/paket:ro" IMAJ verify /paket/DOSYA.zip

Zaman damgası, OpenSSL ile bağımsız olarak da denetlenebilir:
  openssl ts -verify -data gunler/AD.json -in gunler/AD.tsr -token_in -CAfile KOK_SERTIFIKA.pem
%s`

// Export writes a package with the matching records, their proofs, and the
// manifests and timestamps of the files they come from.
func (s *Store) Export(w io.Writer, q Query, now time.Time) (int, error) {
	var pre netip.Prefix
	if q.IP != "" {
		var err error
		if pre, err = netip.ParsePrefix(q.IP); err != nil {
			a, err := netip.ParseAddr(q.IP)
			if err != nil {
				return 0, errors.New("invalid address")
			}
			pre = netip.PrefixFrom(a.Unmap(), a.Unmap().BitLen())
		}
		pre = pre.Masked()
	}
	names, err := s.names()
	if err != nil {
		return 0, err
	}
	var lines [][]byte
	var proofs []*proof
	note := ""
	// Connections that began before the period and were still open then. Their
	// "open" records are in files that are otherwise too old for the query.
	carried := map[string]map[string]bool{} // file -> ids
	first := len(names)
	for i, n := range names {
		m, _, err := s.manifest(n)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return 0, err
		}
		if !m.Last.Before(q.From) {
			first = i
			break
		}
		clear(carried)
		for _, c := range m.StillOpen {
			if carried[c.File] == nil {
				carried[c.File] = map[string]bool{}
			}
			carried[c.File][c.ID] = true
		}
	}
	began := map[string]int{} // index of "open" records from before the period
	dropped := map[int]bool{} // those that turned out to have ended before it
	for i, n := range names {
		m, _, err := s.manifest(n)
		if errors.Is(err, os.ErrNotExist) {
			continue // still open: the caller closes it when the query reaches today
		}
		if err != nil {
			return 0, err
		}
		if i < first && carried[n] == nil || m.First.After(q.To) {
			continue
		}
		over := false
		sum, err := s.read(n, func(line []byte, a *events.Access) *proof {
			if i < first && !(a.Phase == "open" && carried[n][a.ID]) || a.Start.After(q.To) {
				return nil
			}
			if ip, _ := netip.ParseAddr(a.SrcIP); q.IP != "" && !pre.Contains(ip.Unmap()) {
				return nil
			}
			if a.Phase == "open" {
				if a.Start.Before(q.From) {
					began[a.ID] = len(lines)
				}
			} else if a.End.Before(q.From) {
				if k, ok := began[a.ID]; ok {
					dropped[k] = true
				}
				return nil
			}
			if len(lines) >= maxExport {
				over = true
				return nil
			}
			p := &proof{File: n, Path: []string{}}
			lines, proofs = append(lines, bytes.Clone(line)), append(proofs, p)
			return p
		})
		if err != nil {
			return 0, fmt.Errorf("%s: %w", n, err)
		}
		if sum.sha256 != m.SHA256 {
			return 0, fmt.Errorf("%s does not match its manifest", n)
		}
		if over {
			return 0, fmt.Errorf("more than %d records match, choose a shorter time", maxExport)
		}
	}
	keep := 0
	files := map[string]bool{}
	for i := range lines {
		if !dropped[i] {
			lines[keep], proofs[keep] = lines[i], proofs[i]
			files[proofs[i].File] = true
			keep++
		}
	}
	lines, proofs = lines[:keep], proofs[:keep]
	z := zip.NewWriter(w)
	put := func(name string, b []byte) error {
		f, err := z.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Deflate, Modified: now})
		if err == nil {
			_, err = f.Write(b)
		}
		return err
	}
	for _, n := range names {
		if !files[n] {
			continue
		}
		_, raw, err := s.manifest(n)
		if err != nil {
			return 0, err
		}
		if err := put(daysDir+n+manifestSuffix, raw); err != nil {
			return 0, err
		}
		token, err := os.ReadFile(s.path(n, stampSuffix))
		if errors.Is(err, os.ErrNotExist) {
			note += "\nDİKKAT: " + n + " için henüz zaman damgası alınamadı.\n"
			continue
		} else if err != nil {
			return 0, err
		}
		if err := put(daysDir+n+stampSuffix, token); err != nil {
			return 0, err
		}
	}
	var pr bytes.Buffer
	enc := json.NewEncoder(&pr)
	for _, p := range proofs {
		enc.Encode(p)
	}
	table, err := recordsCSV(lines)
	if err != nil {
		return 0, err
	}
	what := q.From.UTC().Format(time.RFC3339) + " - " + q.To.UTC().Format(time.RFC3339)
	if q.IP != "" {
		what += ", IP " + pre.String()
	}
	all := bytes.Join(lines, []byte{'\n'})
	if len(all) > 0 {
		all = append(all, '\n')
	}
	for name, b := range map[string][]byte{
		recordsFile: all, csvFile: table, proofsFile: pr.Bytes(),
		readmeFile: fmt.Appendf(nil, readme, what, now.UTC().Format(time.RFC3339), len(lines), note),
	} {
		if err := put(name, b); err != nil {
			return 0, err
		}
	}
	return len(lines), z.Close()
}

func recordsCSV(lines [][]byte) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("\uFEFF") // makes spreadsheets read it as UTF-8
	w := csv.NewWriter(&b)
	w.Write([]string{"kayit_no", "asama", "hizmet", "kaynak_ip", "kaynak_port", "hedef_ip", "hedef_port", "baslama", "bitis", "gonderilen_bayt", "alinan_bayt", "hesap", "yontem", "istenen_adres", "sonuc_kodu"})
	for _, l := range lines {
		var a events.Access
		if err := json.Unmarshal(l, &a); err != nil {
			return nil, err
		}
		end := ""
		if !a.End.IsZero() {
			end = a.End.UTC().Format("2006-01-02T15:04:05.000Z")
		}
		row := []string{a.ID, a.Phase, a.Service, a.SrcIP, strconv.Itoa(int(a.SrcPort)), a.DstIP, strconv.Itoa(int(a.DstPort)), a.Start.UTC().Format("2006-01-02T15:04:05.000Z"), end,
			strconv.FormatInt(a.BytesSent, 10), strconv.FormatInt(a.BytesReceived, 10), a.Account, a.Method, a.URL, strconv.Itoa(a.Status)}
		for i, v := range row { // a request path must not become a formula
			if v != "" && strings.ContainsRune("=+-@\t\r", rune(v[0])) {
				row[i] = "'" + v
			}
		}
		w.Write(row)
	}
	w.Flush()
	return b.Bytes(), w.Error()
}

// VerifyExport checks a package without needing the archive or its key.
func VerifyExport(r io.ReaderAt, size int64, roots *x509.CertPool) ([]Result, error) {
	z, err := zip.NewReader(r, size)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{}
	for _, f := range z.File {
		rc, err := f.Open()
		if err != nil {
			return nil, err
		}
		n, day := strings.CutPrefix(f.Name, daysDir)
		base, isManifest := strings.CutSuffix(n, manifestSuffix)
		if !isManifest {
			base = strings.TrimSuffix(n, stampSuffix)
		}
		if known := day && base != n && nameRE.MatchString(base) || slices.Contains([]string{recordsFile, csvFile, proofsFile, readmeFile}, f.Name); !known || files[f.Name] != nil {
			rc.Close()
			return nil, fmt.Errorf("unexpected or repeated file %q in the package", f.Name)
		}
		b, err := io.ReadAll(io.LimitReader(rc, 4<<30))
		rc.Close()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", f.Name, err)
		}
		files[f.Name] = append([]byte{}, b...)
	}
	split := func(name string) (out [][]byte) {
		for l := range bytes.Lines(files[name]) {
			out = append(out, bytes.TrimSuffix(l, []byte{'\n'}))
		}
		return out
	}
	lines, proofs := split(recordsFile), split(proofsFile)
	if files[recordsFile] == nil || files[proofsFile] == nil || len(lines) != len(proofs) {
		return nil, errors.New("records and proofs do not belong together")
	}
	table, err := recordsCSV(lines)
	if err != nil {
		return nil, err
	}
	if !bytes.Equal(table, files[csvFile]) {
		return nil, errors.New(csvFile + " differs from the records")
	}
	byFile := map[string]*Result{}
	roots2 := map[string]string{}
	out := []Result{}
	var order []string
	for name, raw := range files {
		n, ok := strings.CutPrefix(name, daysDir)
		if n, ok2 := strings.CutSuffix(n, manifestSuffix); ok && ok2 {
			res := &Result{File: n}
			var m Manifest
			if err := json.Unmarshal(raw, &m); err != nil || m.File != n {
				res.Problems = append(res.Problems, "the manifest is unreadable or belongs to another file")
			}
			res.SHA256, res.Closed, res.Manifest, roots2[n] = m.SHA256, m.Closed, hexSHA(raw), m.MerkleRoot
			if token := files[daysDir+n+stampSuffix]; token == nil {
				res.Unstamped = true
			} else if st, err := checkStamp(token, raw, roots); err != nil {
				res.Problems = append(res.Problems, err.Error())
			} else {
				res.stamped(st, time.Time{})
			}
			byFile[n] = res
			order = append(order, n)
		}
	}
	seen := map[string]bool{}
	for i, l := range lines {
		var p proof
		if err := json.Unmarshal(proofs[i], &p); err != nil {
			return nil, fmt.Errorf("proof %d: %w", i+1, err)
		}
		res := byFile[p.File]
		if res == nil {
			return nil, fmt.Errorf("record %d refers to a missing file", i+1)
		}
		res.Records++
		if root, err := p.check(l); err != nil || root != roots2[p.File] {
			res.Problems = append(res.Problems, fmt.Sprintf("record %d was changed", i+1))
			continue
		}
		at := p.File + " " // the way from the root is different for every record
		for _, step := range p.Path {
			at += step[:1]
		}
		if seen[at] {
			return nil, fmt.Errorf("record %d is in the package twice", i+1)
		}
		seen[at] = true
		var a events.Access
		json.Unmarshal(l, &a) // recordsCSV has read it before
		if a.End.IsZero() {
			a.End = a.Start
		}
		if res.Stamp != nil && !a.End.IsZero() && !res.Late {
			res.stamped(res.Stamp, a.End)
		}
	}
	slices.Sort(order)
	for _, n := range order {
		out = append(out, *byFile[n])
	}
	return out, nil
}

// VerifyDir checks an archive without changing it.
func VerifyDir(dir string, key []byte, roots *x509.CertPool) ([]Result, error) {
	if _, err := os.Stat(dir); err != nil {
		return nil, err
	}
	s, err := openRead(dir, key, time.UTC)
	if err != nil {
		return nil, err
	}
	return s.Verify(roots, time.Now())
}
