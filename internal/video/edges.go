package video

import (
	"encoding/json"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"rootstation.com/broadcast-server/internal/events"
	"rootstation.com/broadcast-server/internal/videolink"
)

// Edge servers give the pieces of a stream to their own viewers. The sessions
// of these viewers are kept here all the same. See videolink.EdgePath.

func (s *Service) edgeRequest(w *counter, r *request, path string) {
	r.quiet = true
	if sub, ok := strings.CutPrefix(path, "live/"); ok && r.Method == http.MethodGet {
		id, rest, _ := strings.Cut(sub, "/")
		quality, file, _ := strings.Cut(rest, "/")
		st := s.station(id)
		if st == nil {
			http.NotFound(w, r.Request)
			return
		}
		defer func() { s.lineOut.Add(r.bytes) }()
		if live := st.quality(quality); live != nil {
			s.liveFile(w, r, st, live, file)
		} else {
			gone(w)
		}
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r.Request)
		return
	}
	body := http.MaxBytesReader(w, r.Body, 32<<20)
	switch path {
	case "open":
		var o videolink.EdgeOpen
		if err := json.NewDecoder(body).Decode(&o); err != nil || !o.Client.IsValid() {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		st := s.station(o.Station)
		if st == nil || !s.validSession(o.Session) {
			http.Error(w, "unknown session", http.StatusNotFound)
			return
		}
		if len(o.Path) > 512 {
			o.Path = o.Path[:512]
		}
		v := &request{Request: &http.Request{Header: http.Header{"User-Agent": {o.Agent}}}, client: o.Client, edge: r.edge}
		v.access = events.Access{ServerID: r.edge, ID: newID(), Phase: "open", Service: events.ServiceHLS, Method: http.MethodGet, URL: o.Path, Status: http.StatusOK,
			SrcIP: o.Client.Addr().Unmap().String(), SrcPort: o.Client.Port(), Start: time.Now().UTC(), Station: st.id, Mount: Mount}
		if a, err := netip.ParseAddrPort(o.Server); err == nil {
			v.access.DstIP, v.access.DstPort = a.Addr().Unmap().String(), a.Port()
		}
		if _, err := s.touch(v, st, o.Session, "video"); err != nil {
			s.metrics.rejected.Add(1)
			refusal(w, err)
			return
		}
		w.WriteHeader(http.StatusOK)
	case "seen":
		var list []videolink.EdgeSeen
		if err := json.NewDecoder(body).Decode(&list); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, s.seen(list, time.Now()))
	default:
		http.NotFound(w, r.Request)
	}
}

// seen takes over a report about viewers on an edge server.
func (s *Service) seen(list []videolink.EdgeSeen, now time.Time) []int {
	out := make([]int, len(list))
	s.viewers.mu.Lock()
	defer s.viewers.mu.Unlock()
	for i, x := range list {
		out[i] = http.StatusNotFound
		st := s.station(x.Station)
		if st == nil {
			continue
		}
		n := max(x.Bytes, 0)
		st.bytesOut.Add(n) // also the last ones of somebody who has left
		s.metrics.bytesOut.Add(n)
		if s.viewers.byKey[x.Session] != nil {
			out[i] = http.StatusForbidden
		} else if v := s.viewers.byKey[x.Session+" "+x.Client.Unmap().String()]; v != nil && v.st == st {
			v.last = now
			v.bytes += n
			out[i] = http.StatusOK
		}
	}
	return out
}
