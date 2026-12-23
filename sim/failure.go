package sim

import (
	"fmt"
	"time"
)

// FailureKind classifies why a run failed.
type FailureKind string

// Failure kinds.
const (
	// FailAssertion: a node called Context.Failf.
	FailAssertion FailureKind = "assertion"
	// FailInvariant: a check registered with AfterEvent returned an error.
	FailInvariant FailureKind = "invariant"
	// FailPanic: code called by the engine panicked.
	FailPanic FailureKind = "panic"
	// FailMutation: a message changed between send and delivery.
	FailMutation FailureKind = "message-mutated"
	// FailLivelock: too many events ran without virtual time advancing.
	FailLivelock FailureKind = "livelock"
	// FailMisuse: the engine's API was used incorrectly.
	FailMisuse FailureKind = "misuse"
)

// Failure describes the first thing that went wrong in a run. It is an error.
type Failure struct {
	// Kind classifies the failure.
	Kind FailureKind
	// At is the virtual time of the failure.
	At time.Duration
	// Seq is the trace sequence number of the failure event.
	Seq uint64
	// Check is the name of the check that failed, for FailInvariant.
	Check string
	// Node is the node involved, or -1.
	Node NodeID
	// Msg explains the failure.
	Msg string
	// Err is the underlying error, if any.
	Err error
	// Stack is the goroutine stack of a panic. It contains addresses, so it is
	// kept out of the trace.
	Stack string
}

// Error implements error.
func (f *Failure) Error() string {
	where := ""
	if f.Node >= 0 {
		where = " on " + f.Node.String()
	}
	return fmt.Sprintf("sim: %s%s at %v (event %d): %s", f.Kind, where, f.At, f.Seq, f.Msg)
}

// Unwrap returns the underlying error.
func (f *Failure) Unwrap() error { return f.Err }
