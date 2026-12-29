package events

import "time"

// Names of the services that read event records.
const (
	ConsumerPanel   = "panel"
	ConsumerArchive = "archive5651"
)

// Service names used in access records.
const (
	ServiceIcecast  = "icecast"
	ServiceHLS      = "hls"
	ServiceSource   = "source"
	ServiceMetadata = "metadata"
	ServiceHTTP     = "http"
	ServicePanel    = "panel"
)

// Access describes one connection or request. It is the only record that
// contains an IP address and must stay separate from statistics.
type Access struct {
	ServerID      string    `json:"server_id"`
	ID            string    `json:"id"`
	Phase         string    `json:"phase"` // "open" or "close"
	Service       string    `json:"service"`
	SrcIP         string    `json:"src_ip"`
	SrcPort       uint16    `json:"src_port"`
	DstIP         string    `json:"dst_ip"`
	DstPort       uint16    `json:"dst_port"`
	Start         time.Time `json:"start"`
	End           time.Time `json:"end,omitzero"`
	BytesSent     int64     `json:"bytes_sent"`
	BytesReceived int64     `json:"bytes_received"`
	Account       string    `json:"account,omitempty"`
	Method        string    `json:"method"`
	URL           string    `json:"url"`
	Status        int       `json:"status"`
	Station       string    `json:"station,omitempty"`
	Mount         string    `json:"mount,omitempty"`
	Reason        string    `json:"reason,omitempty"`
}

// Stat is one line of the statistics spool. Exactly one part is set.
type Stat struct {
	Session *Session `json:"session,omitempty"`
	Minute  *Minute  `json:"minute,omitempty"`
	Song    *Song    `json:"song,omitempty"`
}

// Session describes one finished listening session. It must not contain an IP
// address, a shortened address, the User-Agent or an id shared with Access.
type Session struct {
	ServerID string    `json:"server_id"`
	Station  string    `json:"station"`
	Mount    string    `json:"mount"`
	Kind     string    `json:"kind"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
	Seconds  int64     `json:"seconds"`
	Bytes    int64     `json:"bytes"`
	Country  string    `json:"country"`
	City     string    `json:"city"`
	ASN      uint      `json:"asn"`
	ASOrg    string    `json:"as_org"`
	Player   string    `json:"player"`
	Device   string    `json:"device"`
	Reason   string    `json:"reason"`
}

// Minute is the listener count of a mount at a full minute.
type Minute struct {
	ServerID  string    `json:"server_id"`
	At        time.Time `json:"at"`
	Station   string    `json:"station"`
	Mount     string    `json:"mount"`
	Listeners int       `json:"listeners"`
	Peak      int       `json:"peak"` // most at once in the minute before
	HLS       int       `json:"hls"`
	State     string    `json:"state"`
}

// Song describes one title from its first to its last second on air.
type Song struct {
	ServerID       string    `json:"server_id"`
	Station        string    `json:"station"`
	Mount          string    `json:"mount"`
	Title          string    `json:"title"`
	Start          time.Time `json:"start"`
	End            time.Time `json:"end"`
	ListenersStart int       `json:"listeners_start"`
	ListenersEnd   int       `json:"listeners_end"`
	Joined         int64     `json:"joined"`
	Left           int64     `json:"left"`
}
