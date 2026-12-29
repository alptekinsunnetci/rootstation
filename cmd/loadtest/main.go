// Command loadtest feeds synthetic streams into an engine, attaches many
// listeners and verifies every frame they receive.
package main

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"rootstation.com/broadcast-server/internal/audio"
	"rootstation.com/broadcast-server/internal/auth"
	"rootstation.com/broadcast-server/internal/config"
)

var (
	addr      = flag.String("addr", "127.0.0.1:8000", "engine address")
	tlsAddr   = flag.String("tls-addr", "", "connect listeners to this HTTPS address instead (certificate is not verified)")
	tlsName   = flag.String("tls-name", "localhost", "host name for HTTPS")
	metricsAt = flag.String("metrics", "http://127.0.0.1:8010/metrics", "engine metrics address, empty to skip")
	sources   = flag.Int("sources", 200, "number of streams")
	listeners = flag.Int("listeners", 10000, "number of listeners, spread evenly")
	kbps      = flag.Int("kbps", 128, "bitrate of every stream")
	duration  = flag.Duration("duration", time.Minute, "measuring time after ramp-up")
	ramp      = flag.Duration("ramp", 20*time.Second, "time over which listeners connect")
	slow      = flag.Int("slow", 0, "additional listeners that read at a third of the needed speed")
	stalled   = flag.Int("stalled", 0, "additional listeners that stop reading")
	password  = flag.String("password", "loadtest", "source password of all test stations")
	genConfig = flag.Bool("gen-config", false, "print a stations.json for this test and exit")
	report    = flag.Duration("report", 10*time.Second, "progress interval")
)

var sessions = tls.NewLRUClientSessionCache(64)

type stats struct {
	connected, connectFailed, disconnected atomic.Int64
	bytes, frames, gaps, missed, junk      atomic.Int64
	late                                   [latBuckets]atomic.Int64
	sourceErrors                           atomic.Int64
}

// Delay histogram: 10 ms buckets up to 20 s.
const latBuckets = 2000

func main() {
	flag.Parse()
	if *genConfig {
		printConfig()
		return
	}
	var st stats
	quit := make(chan struct{})
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGINT, syscall.SIGTERM)

	epoch := time.Now()
	var wg sync.WaitGroup
	var ready sync.WaitGroup
	for i := range *sources {
		ready.Add(1)
		wg.Go(func() { runSource(i, epoch, &st, quit, ready.Done) })
	}
	ready.Wait()
	time.Sleep(2 * time.Second)
	fmt.Printf("%d sources on air, connecting %d listeners\n", *sources, *listeners)

	step := *ramp / time.Duration(max(*listeners, 1))
	next := time.Now()
	for i := range *listeners {
		wg.Go(func() { runListener(i%*sources, epoch, &st, quit) })
		next = next.Add(step)
		time.Sleep(time.Until(next))
	}
	for i := range *slow {
		wg.Go(func() { runBadListener(i%*sources, *kbps*1000/8/3, quit) })
	}
	for i := range *stalled {
		wg.Go(func() { runBadListener(i%*sources, 0, quit) })
	}
	for end := time.Now().Add(30 * time.Second); st.connected.Load()+st.connectFailed.Load() < int64(*listeners) && time.Now().Before(end); {
		time.Sleep(50 * time.Millisecond)
	}
	fmt.Printf("ramp-up done: %d connected, %d failed\n", st.connected.Load(), st.connectFailed.Load())
	for i := range st.late {
		st.late[i].Store(0)
	}

	before := scrape()
	start, startBytes := time.Now(), st.bytes.Load()
	lastT, lastB, last := start, startBytes, before
	deadline := time.After(*duration)
	tick := time.NewTicker(*report)
	var peakRSS float64
loop:
	for {
		select {
		case <-deadline:
			break loop
		case <-sig:
			break loop
		case now := <-tick.C:
			b, m := st.bytes.Load(), scrape()
			sec := now.Sub(lastT).Seconds()
			peakRSS = max(peakRSS, m["process_resident_memory_bytes"])
			fmt.Printf("%6.0fs listeners=%d mbps=%.0f engine_cpu=%.2f_cores rss=%.0fMB gaps=%d disconnected=%d\n",
				now.Sub(start).Seconds(), st.connected.Load()-st.disconnected.Load(), float64(b-lastB)*8/1e6/sec,
				(m["process_cpu_seconds_total"]-last["process_cpu_seconds_total"])/sec, m["process_resident_memory_bytes"]/1e6,
				st.gaps.Load(), st.disconnected.Load())
			lastT, lastB, last = now, b, m
		}
	}
	after := scrape()
	sec := time.Since(start).Seconds()
	disconnected := st.disconnected.Load()
	res := map[string]any{
		"measured_seconds": math.Round(sec), "sources": *sources, "listeners_wanted": *listeners, "kbps": *kbps,
		"slow_listeners": *slow, "stalled_listeners": *stalled,
		"listeners_connected": st.connected.Load(), "listeners_failed_to_connect": st.connectFailed.Load(),
		"listeners_disconnected": disconnected, "source_errors": st.sourceErrors.Load(),
		"received_mbps":   math.Round(float64(st.bytes.Load()-startBytes) * 8 / 1e6 / sec),
		"frames_received": st.frames.Load(), "frame_gaps": st.gaps.Load(), "frames_missed": st.missed.Load(), "bytes_not_audio": st.junk.Load(),
		"delay_ms_p50": st.quantile(.5), "delay_ms_p99": st.quantile(.99), "delay_ms_p999": st.quantile(.999), "delay_ms_max": st.quantile(1),
	}
	if len(after) > 0 {
		res["engine_cpu_cores_avg"] = math.Round((after["process_cpu_seconds_total"]-before["process_cpu_seconds_total"])/sec*100) / 100
		res["engine_rss_mb_peak"] = math.Round(max(peakRSS, after["process_resident_memory_bytes"]) / 1e6)
		res["engine_goroutines"] = after["go_goroutines"]
		res["engine_chunks_skipped"] = after["rsbs_chunks_skipped_total"] - before["rsbs_chunks_skipped_total"]
		res["engine_events_dropped"] = after["rsbs_events_dropped_total"]
	}
	close(quit)
	out, _ := json.MarshalIndent(res, "", "  ")
	fmt.Println(string(out))
	wg.Wait()
	if st.gaps.Load() > 0 || disconnected > 0 || st.junk.Load() > 0 || st.sourceErrors.Load() > 0 || st.connected.Load() < int64(*listeners) {
		fmt.Println("RESULT: FAIL")
		os.Exit(1)
	}
	fmt.Println("RESULT: PASS")
}

func stationID(i int) string { return fmt.Sprintf("test%04d", i) }

func printConfig() {
	h, err := auth.HashPassword(*password)
	if err != nil {
		panic(err)
	}
	s := config.Snapshot{}
	for i := range *sources {
		s.Stations = append(s.Stations, config.Station{ID: stationID(i), SourcePasswordHash: h, Mounts: []config.Mount{{Name: "live"}}})
	}
	b, _ := json.MarshalIndent(s, "", " ")
	fmt.Println(string(b))
}

// frameTime is when frame n of every source is due. All sources share the
// epoch, so a listener can compute the delay of each frame it receives.
func frameTime(epoch time.Time, n uint32) time.Time {
	return epoch.Add(audio.Duration(int(n)*1152, 44100))
}

func runSource(i int, epoch time.Time, st *stats, quit chan struct{}, ready func()) {
	first := sync.OnceFunc(ready)
	defer first()
	for {
		err := sourceOnce(i, epoch, quit, first)
		select {
		case <-quit:
			return
		default:
		}
		st.sourceErrors.Add(1)
		fmt.Printf("source %d: %v\n", i, err)
		time.Sleep(time.Second)
	}
}

func sourceOnce(i int, epoch time.Time, quit chan struct{}, onAir func()) error {
	c, err := net.DialTimeout("tcp", *addr, 10*time.Second)
	if err != nil {
		return err
	}
	defer c.Close()
	fmt.Fprintf(c, "SOURCE /%s/live ICE/1.0\r\nAuthorization: Basic %s\r\nContent-Type: audio/mpeg\r\n\r\n",
		stationID(i), base64.StdEncoding.EncodeToString([]byte("source:"+*password)))
	c.SetReadDeadline(time.Now().Add(30 * time.Second))
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil {
		return err
	}
	if !strings.Contains(line, " 200 ") {
		return fmt.Errorf("refused: %s", strings.TrimSpace(line))
	}
	onAir()
	n := uint32(time.Since(epoch) / audio.Duration(1152, 44100))
	for {
		select {
		case <-quit:
			return nil
		default:
		}
		time.Sleep(time.Until(frameTime(epoch, n+4)))
		var b []byte
		for range 4 { // encoders send small bursts
			b = append(b, audio.SynthFrame(audio.MP3, *kbps, uint16(i), n)...)
			n++
		}
		if _, err := c.Write(b); err != nil {
			return err
		}
	}
}

func runListener(src int, epoch time.Time, st *stats, quit chan struct{}) {
	c, r, err := open(src)
	if err != nil {
		if st.connectFailed.Add(1) <= 5 {
			fmt.Printf("listener: %v\n", err)
		}
		return
	}
	defer c.Close()
	st.connected.Add(1)
	go func() { <-quit; c.Close() }()
	p := audio.NewParser(audio.MP3)
	buf := make([]byte, 4<<10)
	var last uint32
	seen, frames := false, 0
	for {
		n, err := r.Read(buf)
		now := time.Now()
		st.bytes.Add(int64(n))
		p.Write(buf[:n], func(f audio.Frame) {
			tag, k, ok := audio.SynthInfo(audio.MP3, f.Data)
			if !ok || int(tag) != src {
				st.junk.Add(int64(len(f.Data)))
				return
			}
			st.frames.Add(1)
			frames++
			if seen && k != last+1 {
				st.gaps.Add(1)
				st.missed.Add(int64(k) - int64(last) - 1)
			}
			seen, last = true, k
			if frames > 300 { // after the start burst
				st.late[min(max(now.Sub(frameTime(epoch, k))/(10*time.Millisecond), 0), latBuckets-1)].Add(1)
			}
		})
		if err != nil {
			select {
			case <-quit:
			default:
				if st.disconnected.Add(1) <= 5 {
					fmt.Printf("listener lost after %d frames: %v\n", frames, err)
				}
			}
			st.junk.Add(p.Discarded())
			return
		}
	}
}

func open(src int) (net.Conn, io.Reader, error) {
	d := net.Dialer{Timeout: 20 * time.Second}
	to := *addr
	if *tlsAddr != "" {
		to = *tlsAddr
	}
	c, err := d.Dial("tcp", to)
	if err != nil {
		return nil, nil, err
	}
	c.(*net.TCPConn).SetReadBuffer(64 << 10)
	if *tlsAddr != "" {
		c = tls.Client(c, &tls.Config{ServerName: *tlsName, InsecureSkipVerify: true, ClientSessionCache: sessions})
	}
	fmt.Fprintf(c, "GET /%s/live HTTP/1.0\r\nUser-Agent: loadtest\r\n\r\n", stationID(src))
	r := bufio.NewReaderSize(c, 4<<10)
	resp, err := http.ReadResponse(r, nil)
	if err == nil && resp.StatusCode != 200 {
		err = fmt.Errorf("status %s", resp.Status)
	}
	if err != nil {
		c.Close()
		return nil, nil, err
	}
	return c, resp.Body, nil
}

// runBadListener reads at rate bytes per second, or not at all, and reconnects when dropped.
func runBadListener(src, rate int, quit chan struct{}) {
	for {
		if c, r, err := open(src); err == nil {
			go func() { <-quit; c.Close() }()
			if rate == 0 {
				select {
				case <-quit:
				case <-time.After(time.Minute):
				}
			} else {
				b := make([]byte, rate/2)
				for {
					if _, err := io.ReadFull(r, b); err != nil {
						break
					}
					time.Sleep(500 * time.Millisecond)
				}
			}
			c.Close()
		}
		select {
		case <-quit:
			return
		case <-time.After(time.Duration(rand.IntN(2000)) * time.Millisecond):
		}
	}
}

func (s *stats) quantile(q float64) int {
	var total, sum int64
	for i := range s.late {
		total += s.late[i].Load()
	}
	if total == 0 {
		return -1
	}
	for i := range s.late {
		sum += s.late[i].Load()
		if float64(sum) >= q*float64(total) {
			return (i + 1) * 10
		}
	}
	return latBuckets * 10
}

func scrape() map[string]float64 {
	out := map[string]float64{}
	if *metricsAt == "" {
		return out
	}
	r, err := (&http.Client{Timeout: 5 * time.Second}).Get(*metricsAt)
	if err != nil {
		return out
	}
	defer r.Body.Close()
	sc := bufio.NewScanner(r.Body)
	for sc.Scan() {
		var v float64
		if k, val, ok := strings.Cut(sc.Text(), " "); ok && !strings.HasPrefix(k, "#") {
			if _, err := fmt.Sscan(val, &v); err == nil {
				out[k] = v
			}
		}
	}
	return out
}
