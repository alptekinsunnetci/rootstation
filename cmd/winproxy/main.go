//go:build windows

// Command winproxy is a Windows service for trying the server with Docker
// Desktop. It takes the public ports and tells the engine who is connecting.
package main

import (
	"flag"
	"fmt"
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

func (r rules) open() (lns []net.Listener, err error) {
	for _, x := range r {
		ln, err := net.Listen("tcp", x[0])
		if err != nil {
			for _, l := range lns {
				l.Close()
			}
			return nil, err
		}
		lns = append(lns, ln)
	}
	return lns, nil
}

type service struct{ rules rules }

func (s service) Execute(_ []string, req <-chan svc.ChangeRequest, st chan<- svc.Status) (bool, uint32) {
	st <- svc.Status{State: svc.StartPending}
	lns, err := s.rules.open()
	if err != nil {
		if l, lerr := eventlog.Open(name); lerr == nil {
			l.Error(1, err.Error())
			l.Close()
		}
		return true, 1
	}
	for i, ln := range lns {
		go forward.Serve(ln, s.rules[i][1])
	}
	const accepts = svc.AcceptStop | svc.AcceptShutdown
	st <- svc.Status{State: svc.Running, Accepts: accepts}
	for r := range req {
		switch r.Cmd {
		case svc.Interrogate:
			st <- r.CurrentStatus
		case svc.Stop, svc.Shutdown:
			st <- svc.Status{State: svc.StopPending}
			for _, ln := range lns {
				ln.Close()
			}
			return false, 0
		}
	}
	return false, 0
}

func main() {
	var r rules
	flag.Var(&r, "forward", "LISTEN=TARGET, for example 0.0.0.0:443=127.0.0.1:18443 (repeatable)")
	flag.Parse()
	if len(r) == 0 {
		log.Fatal("nothing to do, see -help")
	}
	if ok, err := svc.IsWindowsService(); err != nil {
		log.Fatal(err)
	} else if ok {
		if err := svc.Run(name, service{r}); err != nil {
			log.Fatal(err)
		}
		return
	}
	lns, err := r.open()
	if err != nil {
		log.Fatal(err)
	}
	for i, ln := range lns {
		log.Printf("%s -> %s", r[i][0], r[i][1])
		go forward.Serve(ln, r[i][1])
	}
	select {}
}
