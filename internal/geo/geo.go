// Package geo looks up country, city and network in local MaxMind databases.
package geo

import (
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/oschwald/maxminddb-golang/v2"
)

// File names the panel delivers.
const (
	CityFile = "GeoLite2-City.mmdb"
	ASNFile  = "GeoLite2-ASN.mmdb"
)

// Place is all that is kept of an address. City names are approximate.
type Place struct {
	Country string `json:"country,omitempty"` // ISO code
	City    string `json:"city,omitempty"`
	ASN     uint   `json:"asn,omitempty"`
	ASOrg   string `json:"as_org,omitempty"`
}

// Reader reloads the databases when their files change. Without databases
// every lookup returns an empty Place.
type Reader struct {
	dir     string
	mu      sync.RWMutex
	loading sync.Mutex
	dbs     [2]*maxminddb.Reader
	mod     [2]time.Time
	quit    chan struct{}
	once    sync.Once
}

func Open(dir string) *Reader {
	r := &Reader{dir: dir, quit: make(chan struct{})}
	r.Reload()
	go func() {
		t := time.NewTicker(30 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-r.quit:
				return
			case <-t.C:
				r.Reload()
			}
		}
	}()
	return r
}

// Reload opens files that have changed.
func (r *Reader) Reload() {
	r.loading.Lock()
	defer r.loading.Unlock()
	for i, name := range []string{CityFile, ASNFile} {
		path := filepath.Join(r.dir, name)
		var mod time.Time
		if st, err := os.Stat(path); err == nil {
			mod = st.ModTime()
		}
		r.mu.RLock()
		same := mod.Equal(r.mod[i])
		r.mu.RUnlock()
		if same {
			continue
		}
		var db *maxminddb.Reader
		if !mod.IsZero() {
			var err error
			if db, err = maxminddb.Open(path); err != nil {
				slog.Error("location database not usable", "file", name, "err", err)
			}
		}
		r.mu.Lock()
		old := r.dbs[i]
		r.dbs[i], r.mod[i] = db, mod
		r.mu.Unlock()
		if old != nil {
			old.Close()
		}
		if db != nil {
			slog.Info("location database loaded", "file", name, "built", db.Metadata.BuildTime())
		}
	}
}

func (r *Reader) Lookup(ip netip.Addr) (p Place) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if db := r.dbs[0]; db != nil {
		var rec struct {
			Country struct {
				ISO string `maxminddb:"iso_code"`
			} `maxminddb:"country"`
			City struct {
				Names struct {
					EN string `maxminddb:"en"`
				} `maxminddb:"names"`
			} `maxminddb:"city"`
		}
		if db.Lookup(ip).Decode(&rec) == nil {
			p.Country, p.City = rec.Country.ISO, rec.City.Names.EN
		}
	}
	if db := r.dbs[1]; db != nil {
		var rec struct {
			ASN uint   `maxminddb:"autonomous_system_number"`
			Org string `maxminddb:"autonomous_system_organization"`
		}
		if db.Lookup(ip).Decode(&rec) == nil {
			p.ASN, p.ASOrg = rec.ASN, rec.Org
		}
	}
	return p
}

// Built returns the build time of each loaded database.
func (r *Reader) Built() map[string]time.Time {
	r.mu.RLock()
	defer r.mu.RUnlock()
	out := map[string]time.Time{}
	for i, name := range []string{CityFile, ASNFile} {
		if r.dbs[i] != nil {
			out[name] = r.dbs[i].Metadata.BuildTime()
		}
	}
	return out
}

func (r *Reader) Close() {
	r.once.Do(func() { close(r.quit) })
	r.mu.Lock()
	defer r.mu.Unlock()
	for i, db := range r.dbs {
		if db != nil {
			db.Close()
			r.dbs[i] = nil
		}
	}
}

// Check reports whether path is a readable database.
func Check(path string) error {
	db, err := maxminddb.Open(path)
	if err != nil {
		return err
	}
	return db.Close()
}
