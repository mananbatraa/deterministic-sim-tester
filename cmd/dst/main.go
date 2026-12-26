// Command dst runs distributed systems in a deterministic simulation, looks for
// seeds that break them, and replays what it finds.
//
//	dst list
//	dst sweep abd -bug no-write-back -seeds 1000 -out repros
//	dst replay repros/abd-no-write-back-2.json
//
// Run "dst help" for the details.
package main

import (
	"context"
	"os"
	"os/signal"
	"runtime"

	"github.com/mananbatraa/deterministic-sim-tester/internal/cli"
	"github.com/mananbatraa/deterministic-sim-tester/targets"
)

// ballast is how much a sweep may allocate before the garbage collector runs. A
// simulation needs so little memory that the heap would otherwise be collected
// hundreds of times per second, and the cores of a sweep would mostly wait for that.
// Nobody writes to the ballast, so the system never provides memory for it.
const ballast = 128 << 20

func main() {
	heap := make([]byte, ballast)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := cli.Run(ctx, targets.All(), os.Args[1:], os.Stdout, os.Stderr)
	stop()
	runtime.KeepAlive(heap)
	os.Exit(code)
}
