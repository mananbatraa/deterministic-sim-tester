package history

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// Action is what an operation does. Which actions make sense, and which fields
// of [Call] and [Reply] they use, is up to the model that checks the history.
type Action string

// Actions of the models in package lincheck.
const (
	// Read returns the value. Reply.OK reports whether there is one.
	Read Action = "read"
	// Write stores Call.Value.
	Write Action = "write"
	// CAS stores Call.Value if the current value is Call.Old. Reply.OK reports
	// whether it did.
	CAS Action = "cas"
	// Delete removes the value. Reply.OK reports whether there was one.
	Delete Action = "delete"
	// Enqueue adds Call.Value at the end of a queue.
	Enqueue Action = "enqueue"
	// Dequeue takes the value at the front of a queue. Reply.OK is false if the
	// queue was empty.
	Dequeue Action = "dequeue"
	// Acquire takes a lock for the owner named in Call.Value. Reply.OK reports
	// whether the owner got it.
	Acquire Action = "acquire"
	// Release gives back a lock held by the owner named in Call.Value. Reply.OK
	// reports whether the owner held it.
	Release Action = "release"
)

// Call is what a client asks for.
type Call struct {
	// Do is the action.
	Do Action
	// Key names the object: a register, a key of a store, a queue, a lock.
	Key string
	// Value is the argument of the action, if it has one.
	Value string
	// Old is the value that a CAS expects.
	Old string
}

// Reply is what a client was told.
type Reply struct {
	// Value is the value that was read or taken.
	Value string
	// OK is the yes or no of the actions that have one. For the others, Write
	// and Enqueue, it means nothing.
	OK bool
}

// Outcome is what is known about the effect of an operation.
type Outcome string

// Outcomes.
const (
	// OK: the operation took effect, and there is a reply.
	OK Outcome = "ok"
	// Fail: the operation did not take effect and never will.
	Fail Outcome = "fail"
	// Info: it is not known whether the operation took effect, or will.
	Info Outcome = "info"
)

// Moment is a point in a history.
type Moment struct {
	// Pos is the position among all invocations and completions, from 1. It
	// alone decides what happened before what.
	Pos int
	// At is the virtual time. Several events can share one.
	At time.Duration
}

// Op is one operation.
type Op struct {
	// ID is the index of the operation in its history.
	ID int
	// Client is who asked.
	Client int
	// Process is a sequential thread of operations: one ends before the next
	// begins. After an operation with an unknown outcome the client continues
	// as a new process, because the old one may still be busy.
	Process int
	// Call is what was asked for.
	Call Call
	// Outcome is what is known about the effect.
	Outcome Outcome
	// Reply is the answer. It is only set if the outcome is OK.
	Reply Reply
	// Note says why an operation failed or is unknown.
	Note string
	// Invoke is when the client asked.
	Invoke Moment
	// Return is when the client got the answer, or stopped waiting for one. It is
	// zero if the client was still waiting at the end.
	Return Moment
}

// Pending reports whether the client was still waiting when the history ended.
func (o *Op) Pending() bool { return o.Return.Pos == 0 }

// Before reports whether the operation was certainly over when other began, so
// that every explanation has to put it first.
func (o *Op) Before(other *Op) bool {
	return o.Outcome != Info && o.Return.Pos < other.Invoke.Pos
}

// String describes the call like a function call.
func (c Call) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s(", c.Do)
	sep := ""
	if c.Key != "" {
		b.WriteString(c.Key)
		sep = ", "
	}
	switch c.Do {
	case Read, Delete, Dequeue:
	case CAS:
		fmt.Fprintf(&b, "%s%q -> %q", sep, c.Old, c.Value)
	default:
		fmt.Fprintf(&b, "%s%q", sep, c.Value)
	}
	b.WriteByte(')')
	return b.String()
}

// Describe describes the call together with its result.
func (o *Op) Describe() string {
	call := o.Call.String()
	switch o.Outcome {
	case Fail:
		call += " failed"
	case Info:
		call += " = ?"
	default:
		switch o.Call.Do {
		case Write, Enqueue:
		case Read, Dequeue:
			if o.Reply.OK {
				call += " = " + strconv.Quote(o.Reply.Value)
			} else {
				call += " = nothing"
			}
		default:
			call += " = " + strconv.FormatBool(o.Reply.OK)
		}
	}
	if o.Note != "" {
		call += " (" + o.Note + ")"
	}
	return call
}

// String describes the operation on one line, with client and times.
func (o *Op) String() string {
	end := "..."
	if !o.Pending() {
		end = o.Return.At.String()
	}
	return fmt.Sprintf("#%d c%d [%v, %s] %s", o.ID, o.Client, o.Invoke.At, end, o.Describe())
}

// History is a list of operations in the order in which they were invoked.
type History []Op

// String lists the operations, one per line.
func (h History) String() string {
	var b strings.Builder
	for i := range h {
		b.WriteString(h[i].String())
		b.WriteByte('\n')
	}
	return b.String()
}

// ErrInvalid is wrapped by every error of [History.Validate].
var ErrInvalid = errors.New("history: invalid")

// Validate checks that the history is one that a [Recorder] could have written:
// operations are numbered and sorted by invocation, the positions of all events
// are 1, 2, 3 and so on with times that never go back, and every process does one
// thing at a time and nothing after an unknown outcome.
func (h History) Validate() error {
	events := 0
	for i := range h {
		o := &h[i]
		events++
		if !o.Pending() {
			events++
		}
		if err := o.validate(i); err != nil {
			return fmt.Errorf("%w: operation %d: %w", ErrInvalid, i, err)
		}
		if i > 0 && o.Invoke.Pos <= h[i-1].Invoke.Pos {
			return fmt.Errorf("%w: operation %d was invoked before operation %d", ErrInvalid, i, i-1)
		}
	}

	seen := make([]bool, events)
	at := make([]time.Duration, events)
	put := func(i int, m Moment) error {
		if m.Pos < 1 || m.Pos > events {
			return fmt.Errorf("%w: operation %d: position %d is not between 1 and %d", ErrInvalid, i, m.Pos, events)
		}
		if seen[m.Pos-1] {
			return fmt.Errorf("%w: operation %d: position %d is taken", ErrInvalid, i, m.Pos)
		}
		seen[m.Pos-1], at[m.Pos-1] = true, m.At
		return nil
	}
	last := map[int]*Op{} // by process
	for i := range h {
		o := &h[i]
		if err := put(i, o.Invoke); err != nil {
			return err
		}
		if !o.Pending() {
			if err := put(i, o.Return); err != nil {
				return err
			}
		}
		if prev := last[o.Process]; prev != nil {
			switch {
			case prev.Client != o.Client:
				return fmt.Errorf("%w: operation %d: process %d belongs to client %d", ErrInvalid, i, o.Process, prev.Client)
			case prev.Outcome == Info:
				return fmt.Errorf("%w: operation %d: process %d ended with operation %d, whose outcome is unknown", ErrInvalid, i, o.Process, prev.ID)
			case !prev.Before(o):
				return fmt.Errorf("%w: operation %d: process %d is still busy with operation %d", ErrInvalid, i, o.Process, prev.ID)
			}
		}
		last[o.Process] = o
	}
	for i := 1; i < events; i++ {
		if at[i] < at[i-1] {
			return fmt.Errorf("%w: time goes back from %v to %v at position %d", ErrInvalid, at[i-1], at[i], i+1)
		}
	}
	return nil
}

func (o *Op) validate(index int) error {
	switch {
	case o.ID != index:
		return fmt.Errorf("its ID is %d", o.ID)
	case o.Call.Do == "":
		return errors.New("it has no action")
	case o.Outcome != OK && o.Outcome != Fail && o.Outcome != Info:
		return fmt.Errorf("unknown outcome %q", o.Outcome)
	case o.Pending() && o.Outcome != Info:
		return fmt.Errorf("its outcome is %q but it never returned", o.Outcome)
	case o.Pending() && o.Return.At != 0:
		return errors.New("it has a time but no position for its return")
	case !o.Pending() && o.Return.Pos <= o.Invoke.Pos:
		return errors.New("it returned before it was invoked")
	case o.Outcome != OK && o.Reply != Reply{}:
		return fmt.Errorf("its outcome is %q but it has a reply", o.Outcome)
	case o.Invoke.At < 0:
		return errors.New("it was invoked at a negative time")
	}
	for _, s := range []string{string(o.Call.Do), o.Call.Key, o.Call.Value, o.Call.Old, o.Reply.Value, o.Note} {
		if !utf8.ValidString(s) {
			return fmt.Errorf("%q is not valid UTF-8, which JSON cannot carry", s)
		}
	}
	return nil
}
