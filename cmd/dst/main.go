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

	"github.com/mananbatraa/deterministic-sim-tester/internal/cli"
	"github.com/mananbatraa/deterministic-sim-tester/targets"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	code := cli.Run(ctx, targets.All(), os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}
