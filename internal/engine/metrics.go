package engine

import (
	"fmt"
	"io"
	"runtime"
	"runtime/metrics"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// counters holds server-wide counters.
type counters struct {
	listeners, sources, connections atomic.Int64
	refused, rejected, authFailures atomic.Int64
	skipped, redirected, unlogged   atomic.Int64
	addresses                       addresses
	clusterConns                    atomic.Int64
	clusterAddresses                addresses
	mu                              sync.Mutex
	endedBy                         map[string]int64
}

func (c *counters) ended(reason string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.endedBy == nil {
		c.endedBy = map[string]int64{}
	}
	c.endedBy[reason]++
}

func (e *Engine) writeMetrics(w io.Writer) {
	single := func(name, typ, help string, v any) {
		fmt.Fprintf(w, "# HELP rsbs_%s %s\n# TYPE rsbs_%s %s\nrsbs_%s %v\n", name, help, name, typ, name, v)
	}
	c := &e.metrics
	single("uptime_seconds", "gauge", "Seconds since start.", int64(time.Since(e.started).Seconds()))
	single("listeners", "gauge", "Connected listeners.", c.listeners.Load())
	single("sources", "gauge", "Connected sources.", c.sources.Load())
	single("connections", "gauge", "Open client connections.", c.connections.Load())
	single("connections_refused_total", "counter", "Connections over the server limit.", c.refused.Load())
	single("listeners_rejected_total", "counter", "Listeners over a limit.", c.rejected.Load())
	single("auth_failures_total", "counter", "Wrong source passwords.", c.authFailures.Load())
	single("chunks_skipped_total", "counter", "Chunks slow listeners missed.", c.skipped.Load())
	single("listeners_redirected_total", "counter", "Listeners sent to edge servers.", c.redirected.Load())
	single("events_dropped_total", "counter", "Access events lost.", e.access.Dropped.Load())
	single("events_suppressed_total", "counter", "Records of failed requests left out because one address sent too many.", c.unlogged.Load())
	single("event_write_failures_total", "counter", "Failed event file writes.", e.access.WriteFails.Load())
	fmt.Fprint(w, "# HELP rsbs_listener_disconnects_total Ended listeners by reason.\n# TYPE rsbs_listener_disconnects_total counter\n")
	c.mu.Lock()
	for r, n := range c.endedBy {
		fmt.Fprintf(w, "rsbs_listener_disconnects_total{reason=%q} %d\n", r, n)
	}
	c.mu.Unlock()

	mounts := *e.order.Load()
	perMount := func(name, typ, help string, f func(*mount) int64) {
		fmt.Fprintf(w, "# HELP rsbs_mount_%s %s\n# TYPE rsbs_mount_%s %s\n", name, help, name, typ)
		for _, m := range mounts {
			fmt.Fprintf(w, "rsbs_mount_%s{station=%q,mount=%q} %d\n", name, m.station.id, m.name, f(m))
		}
	}
	perMount("listeners", "gauge", "Listeners on the mount.", func(m *mount) int64 { return int64(m.listenerCount()) })
	perMount("state", "gauge", "0 idle, 1 live, 2 hold, 3 backup mount, 4 backup file.", func(m *mount) int64 { return int64(m.State()) })
	perMount("sent_bytes_total", "counter", "Bytes sent to listeners.", func(m *mount) int64 { return m.bytesOut.Load() })
	perMount("received_bytes_total", "counter", "Bytes received from sources.", func(m *mount) int64 { return m.bytesIn.Load() })
	perMount("chunks_skipped_total", "counter", "Chunks slow listeners missed.", func(m *mount) int64 { return m.skipped.Load() })
	perMount("source_connects_total", "counter", "Accepted source connections.", func(m *mount) int64 { return m.sourceConnects.Load() })

	s := []metrics.Sample{{Name: "/memory/classes/heap/objects:bytes"}, {Name: "/memory/classes/total:bytes"}, {Name: "/gc/cycles/total:gc-cycles"}}
	metrics.Read(s)
	cpu, rss := processUsage()
	fmt.Fprint(w, strings.TrimLeft(fmt.Sprintf(`
# TYPE go_goroutines gauge
go_goroutines %d
# TYPE go_memstats_heap_objects_bytes gauge
go_memstats_heap_objects_bytes %d
# TYPE go_memory_total_bytes gauge
go_memory_total_bytes %d
# TYPE go_gc_cycles_total counter
go_gc_cycles_total %d
# TYPE process_cpu_seconds_total counter
process_cpu_seconds_total %.3f
# TYPE process_resident_memory_bytes gauge
process_resident_memory_bytes %d
`, runtime.NumGoroutine(), s[0].Value.Uint64(), s[1].Value.Uint64(), s[2].Value.Uint64(), cpu, rss), "\n"))
}
