package sim

import (
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// NodeID identifies a node. IDs count up from 0 in AddNode order.
type NodeID int

// String returns "n" followed by the number.
func (id NodeID) String() string { return fmt.Sprintf("n%d", int(id)) }

// TimerID identifies one armed timer. IDs are never reused within a run, and
// the zero TimerID is never issued.
type TimerID uint64

// Message is anything a node sends. Treat a message as frozen once sent: the
// engine passes it by reference, and it reports a message that changes in
// flight as a failure, because on a real network the receiver would never see
// that change. Messages must not contain functions or channels.
type Message any

// Node is one process of the system under test. The engine calls it from a
// single thread and never re-enters it.
//
// A crash discards the Node value. On restart the node's [Factory] builds a
// fresh one, so anything that must survive belongs in [Context.Stable] or on
// the node's [Disk].
type Node interface {
	// Start runs once per incarnation, on first boot and after each restart.
	Start(ctx Context)
	// Receive handles a message.
	Receive(ctx Context, from NodeID, msg Message)
	// Timer handles a timer set by this incarnation. tag is the string that
	// was given to SetTimer.
	Timer(ctx Context, id TimerID, tag string)
}

// Factory builds the volatile state of a node at every boot.
type Factory func(id NodeID) Node

// Closer is an optional interface of a [Node] that holds something that the
// garbage collector does not free, such as a program that runs inside of it.
type Closer interface {
	// Close releases what the node holds. The engine calls it once for every
	// incarnation: when the node crashes, or in [Sim.Close]. If the node crashes
	// in the middle of one of its own callbacks, Close runs inside of that
	// callback. It must not have an effect on the simulation.
	Close()
}

// Terminator is an optional interface of a [Node] that does something before it ends when it is asked to, like a
// process with a handler for SIGTERM.
type Terminator interface {
	// Terminate asks the node to finish. It is a callback like Receive: the node may go on for as
	// long as it needs, and [Sim.Kill] ends it if that is too long. It reports false if there is no handler, and
	// then the node is killed at once.
	Terminate(ctx Context) (handled bool)
}

// Context is a node's window onto the simulated world. It is valid only
// during the callback that received it.
//
// If the node is crashed in the middle of a callback, the rest of the
// callback still runs but its effects are discarded, as if the process had
// died at that point.
type Context interface {
	// ID returns the node's own ID.
	ID() NodeID
	// Nodes returns the IDs of all nodes, including this one, in order.
	Nodes() []NodeID
	// Incarnation returns how many times the node has booted, from 1.
	Incarnation() int
	// Now returns the node's monotonic clock: the time since the start of the
	// run, as far as the node can tell. It may run fast or slow (see
	// Config.Clock), so it means nothing to other nodes, but it never goes
	// back.
	Now() time.Duration
	// Wall returns the node's wall clock. It may be wrong and may jump either
	// way.
	Wall() time.Time
	// Send sends msg to a node. The network decides if and when it arrives.
	// A message to oneself skips the network and arrives in a new event at
	// the current time.
	Send(to NodeID, msg Message)
	// SetTimer arms a one-shot timer. A negative delay counts as zero. The
	// delay passes on the node's monotonic clock; jumps of the wall clock do
	// not affect it.
	// Timers die with the incarnation that set them.
	SetTimer(delay time.Duration, tag string) TimerID
	// CancelTimer disarms a timer and reports whether it was still armed.
	CancelTimer(id TimerID) bool
	// Rand returns the random stream of this incarnation.
	Rand() *rng.Rand
	// Stable returns storage that survives crashes.
	Stable() Stable
	// Disk returns the node's file system, which behaves like a real one: see
	// Config.Disk.
	Disk() Disk
	// Buggify reports whether to take a rare path now that is correct but
	// unusual, for example to flush a batch early. name identifies the place in
	// the code. It is always false unless the harness turned it on with
	// [Sim.EnableBuggify], as a fault plan does.
	Buggify(name string) bool
	// Logf adds a line to the trace. The text is part of the trace hash, so
	// it must not contain pointer addresses or other unstable values.
	Logf(format string, args ...any)
	// Failf reports a broken assertion, which ends the run after the current
	// event.
	Failf(format string, args ...any)
}

// Stable is an idealised durable key-value store: writes are atomic, take no
// time and survive every crash.
type Stable interface {
	// Get returns a copy of the value under key.
	Get(key string) ([]byte, bool)
	// Put durably stores a copy of value under key.
	Put(key string, value []byte)
	// Delete removes key and reports whether it was present.
	Delete(key string) bool
	// Keys returns all keys in sorted order.
	Keys() []string
}
