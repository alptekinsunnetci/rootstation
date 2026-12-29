//go:build windows

// Command winproxy is a Windows service for trying the server with Docker
// Desktop. It takes the public ports and tells the engine who is connecting.
package main

import (
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"strings"

	"golang.org/x/sys/windows/svc"
	"golang.org/x/sys/windows/svc/eventlog"

	"rootstation.com/broadcast-server/internal/forward"
)

const name = "rootStationProxy"

type rules [][2]string

func (r *rules) String() string { return fmt.Sprint(*r) }

func (r *rules) Set(s string) error {
	from, to, ok := strings.Cut(s, "=")
	if !ok {
		return fmt.Errorf("%q is not LISTEN=TARGET", s)
	}
	*r = append(*r, [2]string{from, to})
	return nil
}

// start opens all ports and passes on what arrives there.
func start(tcp, udp rules) (ports []io.Closer, err error) {
	defer func() {
		if err != nil {
			stop(ports)
		}
	}()
	for _, x := range tcp {
		ln, err := net.Listen("tcp", x[0])
		if err != nil {
			return ports, err
		}
		ports = append(ports, ln)
		go forward.Serve(ln, x[1])
	}
	for _, x := range udp {
		a, err := net.ResolveUDPAddr("udp", x[0])
		if err != nil {
			return ports, err
		}
		u, err := net.ListenUDP("udp", a)
		if err != nil {
			return ports, err
		}
		ports = append(ports, u)
		go forward.ServeUDP(u, x[1])
	}
	return ports, nil
}

func stop(ports []io.Closer) {
	for _, p := range ports {
		p.Close()
	}
}

type service struct{ tcp, udp rules }

func (s service) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending}
	ports, err := start(s.tcp, s.udp)
	if err != nil {
		if l, lerr := eventlog.Open(name); lerr == nil {
			l.Error(1, err.Error())
			l.Close()
		}
		return true, 1
	}
	const accepts = svc.AcceptStop | svc.AcceptShutdown
	st <- svc.Status{State: svc.Running, Accepts: accepts}
	for r := range req {
		switch r.Cmd {
		case svc.Interrogate:
			st <- r.CurrentStatus
		case svc.Stop, svc.Shutdown:
			st <- svc.Status{State: svc.StopPending}
			stop(ports)
			return false, 0
		}
	}
	return false, 0
}

func main() {
	var r, u rules
	flag.Var(&r, "forward", "LISTEN=TARGET, for example 0.0.0.0:443=127.0.0.1:18443 (repeatable)")
	flag.Var(&u, "forward-udp", "the same for UDP, for example 0.0.0.0:9000=127.0.0.1:19000 (repeatable)")
	flag.Parse()
	if len(r)+len(u) == 0 {
		log.Fatal("nothing to do, see -help")
	}
	if ok, err := svc.IsWindowsService(); err != nil {
		log.Fatal(err)
	} else if ok {
		if err := svc.Run(name, service{r, u}); err != nil {
			log.Fatal(err)
		}
		return
	}
	if _, err := start(r, u); err != nil {
		log.Fatal(err)
	}
	for _, x := range append(r, u...) {
		log.Printf("%s -> %s", x[0], x[1])
	}
	select {}
}
