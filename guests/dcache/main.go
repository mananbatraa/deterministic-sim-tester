//go:build wasip1

// Command dcache runs a node or a client of distributed-cache inside of a simulation. The code of that
// project is used as it is: package node, which cmd/dcache starts as well, and the Go SDK.
//
//	dcache node BUG
//	dcache client BUG TROUBLE SETTLED UNTIL
package main

import (
	"context"
	"log"
	"net"
	"os"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/guest"
	"github.com/mananbatraa/deterministic-sim-tester/guests/raftkv/relay"
	"github.com/mananbatraa/deterministic-sim-tester/targets/dcache/report"
)

const port = ":6379"

func main() {
	log.SetFlags(0)
	bug := os.Args[2]
	switch os.Args[1] {
	case "node":
		log.Panic(serve(bug))
	case "client":
		var times [3]time.Duration
		for i := range times {
			d, err := time.ParseDuration(os.Args[3+i])
			if err != nil {
				log.Panic(err)
			}
			times[i] = d
		}
		if err := work(bug, times[0], times[1], times[2]); err != nil {
			log.Panic(err)
		}
	}
}

// sidecars makes the nodes other than self reachable at their addresses. distributed-cache dials with package
// net, which has only a loopback here, but one with room for any address.
func sidecars(self string) error {
	for i, m := range report.Layout {
		if m.Name == self {
			continue
		}
		l, err := net.Listen("tcp", report.Address(i))
		if err != nil {
			return err
		}
		go func() {
			log.Panic(relay.Serve(l, 3*time.Second, func(ctx context.Context) (net.Conn, error) {
				return guest.DialContext(ctx, "tcp", m.Name+port)
			}))
		}()
	}
	return nil
}
