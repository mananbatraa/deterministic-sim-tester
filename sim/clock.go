package sim

import (
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// Epoch is the wall clock time at which every run starts: midnight UTC on
// 1 January 2026.
var Epoch = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

// Clock gives every node its own idea of time. All methods are pure functions
// of their arguments and of the clock settings in force; at is the true
// virtual time, which never decreases from one call to the next.
//
// A Clock that also implements [Attacher] is attached to its run.
type Clock interface {
	// Now returns the monotonic clock of a node: it may run fast or slow, but
	// it never goes back. Timers follow it.
	Now(id NodeID, at time.Duration) time.Duration
	// Wall returns the wall clock of a node, which may be wrong and may jump
	// either way.
	Wall(id NodeID, at time.Duration) time.Time
	// When returns the earliest true time, not before at, at which the
	// monotonic clock of the node reads local or more. A clock that changes
	// speed later calls [Sim.ClockChanged].
	When(id NodeID, at, local time.Duration) time.Duration
}

// ClockFactory builds a run's clocks around their own random stream.
type ClockFactory func(r *rng.Rand) Clock

// trueClock is the clock of a run that does not configure one.
type trueClock struct{}

func (trueClock) Now(_ NodeID, at time.Duration) time.Duration         { return at }
func (trueClock) Wall(_ NodeID, at time.Duration) time.Time            { return Epoch.Add(at) }
func (trueClock) When(_ NodeID, at, local time.Duration) time.Duration { return max(at, local) }

// Clock returns the clocks that Config.Clock built, for harness code that
// changes their behaviour during the run. Without a Config.Clock every node
// has perfect time.
func (s *Sim) Clock() Clock { return s.clock }

// ClockChanged recomputes when the pending timers of a node go off. A Clock
// must call it after the speed of the node's monotonic clock changed.
func (s *Sim) ClockChanged(id NodeID) {
	n := s.mustLookup(id, "ClockChanged")
	if n == nil {
		return
	}
	// In ID order, so that timers due at the same moment keep their order.
	for i := range n.timers {
		t := &n.timers[i]
		// A device completion does not follow the node's clock, and a timer
		// that came due while the node was paused is no longer in the queue.
		if t.device || !s.queue.Remove(t.handle) {
			continue
		}
		t.handle = s.pushAt(s.clock.When(n.id, s.now, t.due), t.item(n))
	}
}
