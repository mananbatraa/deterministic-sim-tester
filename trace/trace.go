// Package trace defines the record a simulation leaves behind: an ordered
// list of events and a hash that identifies the whole execution.
//
// Two runs are "the same execution" exactly when their trace hashes match.
// The package knows nothing about the simulator, so the engines, the shrinker
// and the viewer can all share it.
package trace

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"strings"
	"time"
)

// NoNode is the Node or Peer of an event that does not involve one.
const NoNode = -1

// Kind classifies an event. Values are part of the trace hash: append new
// kinds at the end and never renumber.
type Kind uint8

// Event kinds.
const (
	KindBoot        Kind = iota + 1 // a node started or restarted
	KindCrash                       // a node lost its volatile state
	KindPause                       // a node stopped processing events
	KindResume                      // a paused node continued
	KindSend                        // a node sent a message
	KindDeliver                     // a node received a message
	KindDrop                        // a message or call was lost
	KindTimerSet                    // a node armed a timer
	KindTimerCancel                 // a node disarmed a timer
	KindTimerFire                   // a timer fired
	KindInvoke                      // the harness called into a node
	KindControl                     // the harness ran a scheduled action
	KindPersist                     // a node wrote stable storage
	KindLog                         // a node logged a line
	KindFailure                     // the run failed
	KindFaultStart                  // a fault with a duration began
	KindFaultEnd                    // that fault ended
	KindDisk                        // a node used its disk
	KindDiskDone                    // a disk operation that takes time completed
	KindDiskCrash                   // a power failure hit a disk with unsynced data
	KindBuggify                     // a node took a rare path on request
	KindGuest                       // a WebAssembly guest ran until it blocked
)

var kindNames = [...]string{
	KindBoot: "boot", KindCrash: "crash", KindPause: "pause", KindResume: "resume",
	KindSend: "send", KindDeliver: "deliver", KindDrop: "drop",
	KindTimerSet: "timer-set", KindTimerCancel: "timer-cancel", KindTimerFire: "timer-fire",
	KindInvoke: "invoke", KindControl: "control", KindPersist: "persist",
	KindLog: "log", KindFailure: "failure",
	KindFaultStart: "fault-start", KindFaultEnd: "fault-end",
	KindDisk: "disk", KindDiskDone: "disk-done", KindDiskCrash: "disk-crash",
	KindBuggify: "buggify", KindGuest: "guest",
}

// String returns the kind's stable lower-case name.
func (k Kind) String() string {
	if int(k) < len(kindNames) && kindNames[k] != "" {
		return kindNames[k]
	}
	return fmt.Sprintf("kind(%d)", uint8(k))
}

// Event is one step of an execution.
type Event struct {
	// Seq numbers events from 1 in the order they happened.
	Seq uint64
	// At is the virtual time since the start of the run.
	At time.Duration
	// Kind says what happened.
	Kind Kind
	// Node is where it happened, Peer the other end of a message. Both are
	// NoNode when they do not apply.
	Node, Peer int
	// Lamport is the node's logical clock after the event: if event a could
	// have caused event b, a's value is smaller.
	Lamport uint64
	// Ref links related events: the message ID of a send and its deliveries
	// or drops, the timer ID of a set, cancel or fire, the fault ID of a
	// start and end, the operation ID of a disk sync and its completion.
	Ref uint64
	// Name is the message type, timer tag, action name, storage key or
	// file name.
	Name string
	// Digest is a hash of the payload, if there is one.
	Digest uint64
	// Detail is free text: a log line, a drop reason, a failure message.
	Detail string
}

// String formats the event on one line for humans.
func (e Event) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "#%d %v %s", e.Seq, e.At, e.Kind)
	if e.Node != NoNode {
		fmt.Fprintf(&b, " n%d", e.Node)
	}
	if e.Peer != NoNode {
		fmt.Fprintf(&b, " peer=n%d", e.Peer)
	}
	if e.Name != "" {
		fmt.Fprintf(&b, " %s", e.Name)
	}
	if e.Ref != 0 {
		fmt.Fprintf(&b, " ref=%d", e.Ref)
	}
	if e.Digest != 0 {
		fmt.Fprintf(&b, " digest=%016x", e.Digest)
	}
	if e.Detail != "" {
		fmt.Fprintf(&b, " %q", e.Detail)
	}
	return b.String()
}

// Sink receives events as they happen.
type Sink interface {
	Emit(e Event)
}

// SinkFunc adapts a function to a Sink.
type SinkFunc func(e Event)

// Emit calls f.
func (f SinkFunc) Emit(e Event) { f(e) }

// Recorder is a Sink that keeps every event in memory.
type Recorder struct {
	// Events are the recorded events in order.
	Events []Event
}

// Emit appends e.
func (r *Recorder) Emit(e Event) { r.Events = append(r.Events, e) }

// Hash identifies an execution.
type Hash [sha256.Size]byte

// String returns the first 16 bytes in hex, plenty to tell runs apart.
func (h Hash) String() string { return hex.EncodeToString(h[:16]) }

// Hasher is a Sink that folds events into a Hash.
type Hasher struct {
	h   hash.Hash
	buf []byte
}

// NewHasher returns an empty Hasher.
func NewHasher() *Hasher { return &Hasher{h: sha256.New()} }

// Emit folds e into the hash.
func (h *Hasher) Emit(e Event) {
	b := h.buf[:0]
	b = append(b, byte(e.Kind))
	b = binary.AppendUvarint(b, e.Seq)
	b = binary.AppendVarint(b, int64(e.At))
	b = binary.AppendVarint(b, int64(e.Node))
	b = binary.AppendVarint(b, int64(e.Peer))
	b = binary.AppendUvarint(b, e.Lamport)
	b = binary.AppendUvarint(b, e.Ref)
	b = binary.LittleEndian.AppendUint64(b, e.Digest)
	b = appendString(b, e.Name)
	b = appendString(b, e.Detail)
	h.buf = b
	h.h.Write(b)
}

// Sum returns the hash of the events so far combined with extra, which lets
// an engine mix in end-of-run state such as random draw counts. It does not
// disturb the Hasher; more events may follow.
func (h *Hasher) Sum(extra []byte) Hash {
	return sha256.Sum256(append(h.h.Sum(nil), extra...))
}

func appendString(b []byte, s string) []byte {
	b = binary.AppendUvarint(b, uint64(len(s)))
	return append(b, s...)
}

// Divergence describes the first point where two traces differ.
type Divergence struct {
	// Index is the position of the first difference.
	Index int
	// A and B are the differing events; nil when that trace ended first.
	A, B *Event
	// Before holds the last few events the traces had in common.
	Before []Event
}

// contextEvents is how many common events a Divergence keeps.
const contextEvents = 5

// String explains the divergence over several lines.
func (d *Divergence) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "traces diverge at event %d\n", d.Index+1)
	for _, e := range d.Before {
		fmt.Fprintf(&b, "    %s\n", e)
	}
	side := func(label string, e *Event) {
		if e == nil {
			fmt.Fprintf(&b, "  %s (trace ended)\n", label)
			return
		}
		fmt.Fprintf(&b, "  %s %s\n", label, e)
	}
	side("A", d.A)
	side("B", d.B)
	return strings.TrimSuffix(b.String(), "\n")
}

// Compare returns the first difference between two traces, or nil if they are
// identical.
func Compare(a, b []Event) *Divergence {
	n := min(len(a), len(b))
	i := 0
	for i < n && a[i] == b[i] {
		i++
	}
	if i == len(a) && i == len(b) {
		return nil
	}
	d := &Divergence{Index: i, Before: append([]Event(nil), a[max(0, i-contextEvents):i]...)}
	if i < len(a) {
		e := a[i]
		d.A = &e
	}
	if i < len(b) {
		e := b[i]
		d.B = &e
	}
	return d
}
