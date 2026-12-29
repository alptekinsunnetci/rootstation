package engine

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"
)

// Browsers need the address for UDP in the answer of the server. It is the
// one that they have reached by HTTP. Behind a router that translates
// addresses this one is private, so what the DNS says about the domain of
// the streams is offered, too.

type publicAddrs struct {
	mu    sync.Mutex
	name  string
	until time.Time
	list  []netip.Addr
}

func (p *publicAddrs) get(ctx context.Context, name string) []netip.Addr {
	if name == "" {
		return nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.name != name || time.Now().After(p.until) {
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		list, err := net.DefaultResolver.LookupNetIP(ctx, "ip", name)
		if p.until = time.Now().Add(5 * time.Minute); err != nil {
			p.until = time.Now().Add(20 * time.Second)
		}
		if err == nil || p.name != name {
			p.list = list
		}
		p.name = name
	}
	return p.list
}

// udpAddrs lists where the visitor of a request can send UDP to.
func (e *Engine) udpAddrs(r *http.Request) string {
	port := uint16(e.video.udp.Load())
	if port == 0 {
		return ""
	}
	var list []netip.Addr
	add := func(a netip.Addr) {
		if a = a.Unmap().WithZone(""); a.IsValid() && !a.IsUnspecified() && !slices.Contains(list, a) && len(list) < 4 {
			list = append(list, a)
		}
	}
	var here netip.Addr
	if la, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr); ok {
		if a, err := netip.ParseAddrPort(la.String()); err == nil {
			here = a.Addr().Unmap()
		}
	}
	if here.IsGlobalUnicast() && !here.IsPrivate() {
		add(here)
	} else {
		for _, a := range e.video.names.get(r.Context(), e.snap.Load().TLS.StreamDomain) {
			add(a)
		}
		add(here)
	}
	var out []string
	for _, a := range list {
		out = append(out, netip.AddrPortFrom(a, port).String())
	}
	return strings.Join(out, " ")
}
