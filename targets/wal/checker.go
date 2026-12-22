package wal

import (
	"bytes"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// restartDelay is how long a process that gave up takes to come back.
const restartDelay = 5 * time.Millisecond

// Checker is an Observer that fails the run when a Log breaks its promises:
// an acknowledged value must be there after every recovery, and no value may
// appear that was never appended. It restarts the process after a fatal
// error.
type Checker struct {
	s      *sim.Sim
	node   sim.NodeID
	values [][]byte // what the log should contain
	safe   int      // how many of them were promised
	stats  CheckerStats
}

// CheckerStats counts what a Checker saw.
type CheckerStats struct {
	// Acked counts acknowledged values, Recoveries completed recoveries and
	// Fatals fatal errors.
	Acked, Recoveries, Fatals int
}

// NewChecker returns the checker for the log on a node of s.
func NewChecker(s *sim.Sim, node sim.NodeID) *Checker { return &Checker{s: s, node: node} }

// Stats returns the counters so far.
func (c *Checker) Stats() CheckerStats { return c.stats }

// Recovered implements Observer.
func (c *Checker) Recovered(ctx sim.Context, values [][]byte) {
	c.stats.Recoveries++
	if len(values) < c.safe {
		ctx.Failf("acknowledged value %d is lost: only %d values recovered", c.safe, len(values))
		return
	}
	for i, v := range values {
		if i >= len(c.values) || !bytes.Equal(v, c.values[i]) {
			ctx.Failf("recovered a value %d that was never appended", i+1)
			return
		}
	}
	// Whoever reads the log now sees these values, so they must stay.
	c.values, c.safe = c.values[:len(values)], len(values)
}

// Appended implements Observer.
func (c *Checker) Appended(ctx sim.Context, seq uint64, value []byte) {
	if seq != uint64(len(c.values))+1 {
		ctx.Failf("value %d was appended after value %d", seq, len(c.values))
		return
	}
	c.values = append(c.values, bytes.Clone(value))
}

// Acked implements Observer.
func (c *Checker) Acked(_ sim.Context, seq uint64) {
	c.stats.Acked += max(int(seq)-c.safe, 0)
	c.safe = max(c.safe, int(seq))
}

// Fatal implements Observer.
func (c *Checker) Fatal(ctx sim.Context, err error) {
	c.stats.Fatals++
	ctx.Logf("giving up: %v", err)
	failed := c.s.Node(c.node)
	c.s.At(c.s.Now(), "exit", func() {
		if c.s.Node(c.node) == failed { // a crash may have come first
			c.s.Kill(c.node)
		}
	})
	c.s.At(c.s.Now()+restartDelay, "restart", func() { c.s.Restart(c.node) })
}
