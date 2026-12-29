package engine

import (
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/events"
)

// accountHeader carries the signed-in account from the panel to the access
// record. It never leaves the server.
const accountHeader = "X-Rsbs-Account"

const (
	requestTime = time.Minute      // enough for an HLS segment at 13 kbit/s
	panelTime   = 30 * time.Minute // uploads and exports
	junkPerMin  = 60               // records of failed requests per address
	smallPerMin = 600              // records of single requests, such as for the player page
)

// addrCount keeps scanners from filling the disk with access records.
type addrCount struct {
	mu    sync.Mutex
	since time.Time
	n     map[netip.Prefix]int
}

func (j *addrCount) allow(a netip.Addr, perMin int) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if now := time.Now(); now.Sub(j.since) >= time.Minute || len(j.n) >= 100000 {
		j.since, j.n = now, map[netip.Prefix]int{}
	}
	k := auth.Key(a)
	j.n[k]++
	return j.n[k] <= perMin
}

const serverHeader = "rootStation Broadcast Server"

// clientAddr is the peer address, or the forwarded one if a trusted proxy sent it.
func (e *Engine) clientAddr(r *http.Request) netip.AddrPort {
	ap, _ := netip.ParseAddrPort(r.RemoteAddr)
	ap = netip.AddrPortFrom(ap.Addr().Unmap(), ap.Port())
	if !e.cfg.Trusted(ap.Addr()) {
		return ap
	}
	hops := strings.Split(strings.Join(r.Header.Values("X-Forwarded-For"), ","), ",")
	for i := len(hops) - 1; i >= 0; i-- {
		a, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break
		}
		ap = netip.AddrPortFrom(a.Unmap(), 0)
		if !e.cfg.Trusted(a) {
			break
		}
	}
	return ap
}

// newAccess fills in everything that is known when a request arrives.
func (e *Engine) newAccess(r *http.Request, service string) events.Access {
	src := e.clientAddr(r)
	a := events.Access{
		ServerID: e.cfg.ServerID, ID: newID(), Phase: "open", Service: service,
		SrcIP: src.Addr().String(), SrcPort: src.Port(), Start: time.Now().UTC(),
		Method: r.Method, URL: safeURL(r.URL), Status: http.StatusOK,
	}
	if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if d, err := netip.ParseAddrPort(la.String()); err == nil {
			a.DstIP, a.DstPort = d.Addr().Unmap().String(), d.Port()
		}
	}
	return a
}

func (e *Engine) closeAccess(a events.Access) {
	a.Phase, a.End = "close", time.Now().UTC()
	e.access.Append(a)
}

// safeURL drops secrets some old clients put into the query.
func safeURL(u *url.URL) string {
	s := u.EscapedPath()
	if u.RawQuery != "" {
		parts := strings.Split(u.RawQuery, "&")
		for i, p := range parts {
			k, _, _ := strings.Cut(p, "=")
			switch strings.ToLower(k) {
			case "pass", "password", "token", "key", "auth", "s":
				parts[i] = k + "=REDACTED"
			}
		}
		s += "?" + strings.Join(parts, "&")
	}
	if len(s) > 512 {
		s = s[:512]
	}
	return s
}

func requestHost(r *http.Request) string {
	h := r.Host
	if i := strings.LastIndexByte(h, ':'); i > 0 && !strings.HasSuffix(h, "]") {
		h = h[:i]
	}
	return strings.ToLower(strings.TrimSuffix(h, "."))
}

// newPanelProxy forwards requests for the panel's host name. The panel only
// listens on loopback and trusts these headers.
func (e *Engine) newPanelProxy() http.Handler {
	if e.cfg.PanelUpstream == "" {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, "panel is not installed", http.StatusServiceUnavailable)
		})
	}
	return &httputil.ReverseProxy{
		Rewrite: func(p *httputil.ProxyRequest) {
			p.SetURL(&url.URL{Scheme: "http", Host: e.cfg.PanelUpstream})
			p.Out.Host = p.In.Host
			p.Out.Header.Set("X-Forwarded-For", e.clientAddr(p.In).Addr().String())
			p.Out.Header.Set("X-Forwarded-Proto", "http")
			if isSecure(p.In) {
				p.Out.Header.Set("X-Forwarded-Proto", "https")
			}
		},
		ModifyResponse: func(r *http.Response) error {
			r.Header.Del("Server")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			// Other errors can contain the address of the visitor.
			if op := (*net.OpError)(nil); errors.As(err, &op) && op.Op == "dial" {
				slog.Warn("panel not reachable", "err", err)
			}
			http.Error(w, "the panel is not reachable, streams are not affected", http.StatusBadGateway)
		},
	}
}

// redirectHandler serves port 80 next to HTTPS.
func (e *Engine) redirectHandler() http.Handler {
	full := e.publicHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setTimes(w, e.requestTime)
		t := e.snap.Load().TLS
		host := requestHost(r)
		if !slices.Contains(t.Domains(), host) || t.PlainListeners && host == t.StreamDomain && (r.Method == http.MethodGet || r.Method == http.MethodHead) {
			if slices.Contains(t.Domains(), host) || len(t.Domains()) == 0 {
				full.ServeHTTP(w, r)
				return
			}
			http.Error(w, "unknown host", http.StatusNotFound)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			refusePlain(w, "use HTTPS or the plain encoder port")
			return
		}
		http.Redirect(w, r, "https://"+host+r.URL.RequestURI(), http.StatusPermanentRedirect)
	})
}

// refusePlain never lets a client repeat its password in clear text.
func refusePlain(w http.ResponseWriter, msg string) {
	w.Header().Set("Connection", "close")
	http.Error(w, msg, http.StatusForbidden)
}

// recorder logs ordinary, non-hijacked requests.
type recorder struct {
	http.ResponseWriter
	status   int
	bytes    int64
	hijacked bool
	quiet    bool // somebody else writes the access record
	access   *events.Access

	extend time.Duration // large downloads may go on for so long after each piece
	next   time.Time
}

func (r *recorder) WriteHeader(c int) {
	if r.status == 0 {
		r.status = c
	}
	if a := r.Header().Get(accountHeader); a != "" {
		r.access.Account = a
		r.Header().Del(accountHeader)
	}
	r.ResponseWriter.WriteHeader(c)
}

func (r *recorder) Write(b []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	if r.extend > 0 {
		if now := time.Now(); now.After(r.next) {
			setTimes(r.ResponseWriter, r.extend)
			r.next = now.Add(r.extend / 30)
		}
	}
	n, err := r.ResponseWriter.Write(b)
	r.bytes += int64(n)
	return n, err
}

func (r *recorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

func (e *Engine) publicHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		a := e.newAccess(r, events.ServiceHTTP)
		rec := &recorder{ResponseWriter: w, access: &a}
		setTimes(w, e.requestTime)
		defer func() { // also when the proxy gives up because the client is gone
			if rec.hijacked || rec.quiet {
				return // the connection handler writes its own records
			}
			if a.Status = rec.status; a.Status == 0 {
				a.Status = http.StatusOK
			}
			a.BytesSent = rec.bytes
			e.logRequest(a, e.clientAddr(r).Addr())
		}()
		h := w.Header()
		h.Set("Server", serverHeader)
		h.Set("Access-Control-Allow-Origin", "*")
		h.Set("X-Content-Type-Options", "nosniff")
		if d := e.snap.Load().TLS.PanelDomain; d != "" && requestHost(r) == d {
			a.Service = events.ServicePanel
			setTimes(w, panelTime)
			if r.Method == http.MethodGet && (strings.HasSuffix(r.URL.Path, "/file") || strings.HasPrefix(r.URL.Path, "/api/v1/backups/download/")) {
				rec.extend = panelTime
			}
			h.Del("Access-Control-Allow-Origin")
			switch {
			case isSecure(r) || len(e.tlsAddrs) == 0:
				e.panel.ServeHTTP(rec, r)
			case r.Method == http.MethodGet || r.Method == http.MethodHead:
				http.Redirect(rec, r, "https://"+d+r.URL.RequestURI(), http.StatusPermanentRedirect)
			default:
				refusePlain(rec, "use HTTPS")
			}
		} else if e.blocked(e.clientAddr(r).Addr()) {
			http.Error(rec, "blocked", http.StatusForbidden)
		} else {
			e.route(rec, r)
		}
	})
}

// logRequest writes the record of a single request. Those that cost a client
// next to nothing are limited per address, or anybody could fill the disk and
// push out the records of listeners and sources.
func (e *Engine) logRequest(a events.Access, ip netip.Addr) {
	switch perRequest := a.Service == events.ServiceHLS && e.snap.Load().Limits.LogHLSRequests; {
	case a.Account != "":
		e.closeAccess(a)
		return
	case a.Status >= 400 && !e.junk.allow(ip, junkPerMin), a.Status < 400 && !perRequest && !e.small.allow(ip, smallPerMin):
		e.metrics.unlogged.Add(1)
		return
	}
	a.Phase, a.End = "close", time.Now().UTC()
	e.access.AppendMinor(a)
}

func (e *Engine) route(w *recorder, r *http.Request) {
	if (r.Method != http.MethodOptions || isWHEP(r.URL.Path)) && e.routeVideo(w, r) {
		return
	}
	switch r.Method {
	case "SOURCE", http.MethodPut:
		e.handleSource(w, r)
		return
	case http.MethodOptions:
		h := w.Header()
		h.Set("Access-Control-Allow-Methods", "GET, HEAD, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Icy-MetaData, Range")
		h.Set("Access-Control-Max-Age", "86400")
		w.WriteHeader(http.StatusNoContent)
		return
	case http.MethodGet, http.MethodHead, http.MethodPost:
	default:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	switch r.URL.Path {
	case "/admin/metadata", "/admin/metadata.xsl":
		e.handleMetadata(w, r)
		return
	case "/status-json.xsl":
		e.handleStatusJSON(w, r)
		return
	case "/stations", "/stations/":
		if e.snap.Load().Directory {
			e.directory(w, r)
			return
		}
	case "/":
		// Written by an administrator, so it may contain anything, scripts included.
		if page := e.snap.Load().HomePage; page != "" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Cache-Control", "no-cache")
			io.WriteString(w, page)
			return
		}
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		msg := serverHeader + " " + Version + "\nLicensed under the rootStation Community License.\n"
		if e.cfg.SourceURL != "" {
			msg += "Source code: " + e.cfg.SourceURL + "\n"
		}
		io.WriteString(w, msg)
		return
	}
	if r.Method != http.MethodPost && (e.routePlayer(w, r) || e.routeHLS(w, r)) {
		return
	}
	if m := e.lookup(r.URL.Path); m != nil && r.Method != http.MethodPost {
		e.handleListener(w, r, m)
		return
	}
	http.Error(w, "not found", http.StatusNotFound)
}

// sourceAuth checks the station password. It writes the error response itself.
func (e *Engine) sourceAuth(w *recorder, r *http.Request, m *mount) bool {
	user, pw, ok := r.BasicAuth()
	if !ok { // only a probe
		w.Header().Set("WWW-Authenticate", `Basic realm="rootStation"`)
		http.Error(w, "authentication required", http.StatusUnauthorized)
		return false
	}
	try, err := e.guard.Load().Begin(e.clientAddr(r).Addr(), m.station.id)
	if err == nil {
		right := false
		if hash := m.station.cfg.Load().SourcePasswordHash; hash != "" && (user == "source" || user == "") {
			right, err = e.verifier.Verify(hash, pw)
		}
		switch {
		case err != nil:
			try.Cancel()
		case right:
			try.Passed()
			w.access.Account = m.station.id + "/source"
			return true
		default:
			try.Failed()
			e.metrics.authFailures.Add(1)
			w.Header().Set("WWW-Authenticate", `Basic realm="rootStation"`)
			http.Error(w, "authentication required", http.StatusUnauthorized)
			return false
		}
	}
	if errors.Is(err, auth.ErrBlocked) {
		w.Header().Set("Retry-After", "300")
		http.Error(w, err.Error(), http.StatusTooManyRequests)
	} else {
		w.Header().Set("Retry-After", "5")
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
	}
	return false
}
