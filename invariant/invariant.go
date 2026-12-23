// Package invariant states what must be true in a run, and checks it while the
// run is going on.
//
// Safety properties say that something bad never happens. [Checks.Always] looks
// after every single event, so the failure is reported at the event that caused
// it and not when the damage is found at the end. [Fixed] and [Monotonic]
// remember history for the usual shapes of such properties: at most one leader
// per term, a committed entry never changes, a commit index never goes back.
//
// Liveness properties say that something good happens in the end. They only
// make sense once the trouble is over: combine [Checks.Eventually] and
// [Checks.Settles] with the time at which a fault plan heals.
package invariant

import (
	"cmp"
	"errors"
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// ErrNotYet can be returned by a condition that is not met, when there is
// nothing more to say about it.
var ErrNotYet = errors.New("the condition is not met")

// Checks are the invariants of one run. A check that fails ends the run with a
// failure of kind sim.FailInvariant whose Check is the name of the invariant.
//
// Conditions must only look at the simulation and never change it.
type Checks struct {
	s       *sim.Sim
	pending []*liveness
}

// New returns an empty set of checks for a run.
func New(s *sim.Sim) *Checks { return &Checks{s: s} }

// Always requires that check returns nil after every event.
func (c *Checks) Always(name string, check func() error) { c.s.AfterEvent(name, check) }

// LivenessError reports a condition that was not met in time.
type LivenessError struct {
	// From and Deadline are the limits of the time that the condition had.
	From, Deadline time.Duration
	// Err is what the condition said last.
	Err error
	// Broken reports that the condition had been met at the deadline as
	// [Checks.Settles] demands, and failed later.
	Broken bool
}

// Error implements error.
func (e *LivenessError) Error() string {
	if e.Broken {
		return fmt.Sprintf("held at %v but not any more: %v", e.Deadline, e.Err)
	}
	return fmt.Sprintf("not met within %v, from %v to %v: %v", e.Deadline-e.From, e.From, e.Deadline, e.Err)
}

// Unwrap returns what the condition said.
func (e *LivenessError) Unwrap() error { return e.Err }

type liveness struct {
	name           string
	from, deadline time.Duration
	cond           func() error
	stays          bool // Settles rather than Eventually
	met            bool
}

// Eventually requires that cond returns nil at some moment between from and
// from plus within. It is asked after every event from then on, until it does.
// The error it returns explains what is missing.
func (c *Checks) Eventually(name string, from, within time.Duration, cond func() error) {
	c.live(&liveness{name: name, from: from, deadline: model.AddTime(from, max(within, 0)), cond: cond})
}

// Settles requires that cond returns nil from the time from plus within on,
// after every event until the run ends. Before that it may come and go. Use it
// for states that are reached and then stay, such as replicas that agree.
func (c *Checks) Settles(name string, from, within time.Duration, cond func() error) {
	c.live(&liveness{name: name, from: from, deadline: model.AddTime(from, max(within, 0)), cond: cond, stays: true})
}

// Progress requires that a count goes up within a time that begins at from. Use
// it to ask whether a system works again after its faults have healed. count must
// never go down.
func (c *Checks) Progress(name string, from, within time.Duration, count func() int) {
	if count == nil {
		c.s.AfterEvent(name, nil) // reports the misuse
		return
	}
	noted, before := false, 0
	c.s.At(from, "note progress: "+name, func() { noted, before = true, count() })
	c.Eventually(name, from, within, func() error {
		if !noted || count() <= before {
			return fmt.Errorf("the count stays at %d", before)
		}
		return nil
	})
}

func (c *Checks) live(l *liveness) {
	if l.cond == nil {
		c.s.AfterEvent(l.name, nil) // reports the misuse
		return
	}
	c.pending = append(c.pending, l)
	// Without this event the deadline could pass unnoticed in a quiet run.
	c.s.At(l.deadline, "deadline: "+l.name, func() {})
	c.s.AfterEvent(l.name, func() error { return l.check(c.s.Now()) })
}

func (l *liveness) check(now time.Duration) error {
	if l.stays && now < l.deadline || !l.stays && (l.met || now < l.from) {
		return nil
	}
	err := l.cond()
	switch {
	case err == nil:
		l.met = true
		return nil
	case l.stays && l.met:
		return &LivenessError{From: l.from, Deadline: l.deadline, Err: err, Broken: true}
	case now >= l.deadline:
		return &LivenessError{From: l.from, Deadline: l.deadline, Err: err}
	}
	return nil
}

// Pending returns the names of the liveness properties that were not decided,
// in the order in which they were added. After a run without a failure, that
// means that the run was too short: it ended before the deadline.
func (c *Checks) Pending() []string {
	var names []string
	for _, l := range c.pending {
		if !l.met {
			names = append(names, l.name)
		}
	}
	return names
}

// Fixed checks that every key has one value for good, whoever reports it. The
// leader of a term and the log entry at a committed index are of this kind. The
// zero value is ready to use.
type Fixed[K, V comparable] struct{ values map[K]V }

// Observe records the value of a key. It returns an error if another value was
// observed before.
func (f *Fixed[K, V]) Observe(key K, value V) error {
	old, seen := f.values[key]
	if seen && old != value {
		return fmt.Errorf("%v was %v and is now %v", key, old, value)
	}
	if !seen {
		if f.values == nil {
			f.values = map[K]V{}
		}
		f.values[key] = value
	}
	return nil
}

// Get returns the value of a key, and whether it is known.
func (f *Fixed[K, V]) Get(key K) (V, bool) {
	v, ok := f.values[key]
	return v, ok
}

// Len returns how many keys are known.
func (f *Fixed[K, V]) Len() int { return len(f.values) }

// Monotonic checks that the value of every key never goes down. A node's term
// and its commit index are of this kind. The zero value is ready to use.
type Monotonic[K comparable, V cmp.Ordered] struct{ values map[K]V }

// Observe records the current value of a key. It returns an error if a larger
// one was observed before.
func (m *Monotonic[K, V]) Observe(key K, value V) error {
	if old, seen := m.values[key]; seen && value < old {
		return fmt.Errorf("%v went back from %v to %v", key, old, value)
	}
	if m.values == nil {
		m.values = map[K]V{}
	}
	m.values[key] = value
	return nil
}

// Forget drops what is known about a key, for example when a node has lost its
// volatile state in a crash and may start over.
func (m *Monotonic[K, V]) Forget(key K) { delete(m.values, key) }
