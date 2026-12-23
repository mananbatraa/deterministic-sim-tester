package lincheck

import (
	"encoding/binary"
	"slices"
	"strconv"
	"strings"

	"github.com/mananbatraa/deterministic-sim-tester/history"
)

// State is a state of the object that a [Model] describes. States are
// immutable.
type State interface {
	// Step carries out a call. It returns the next state, or false if the call
	// cannot give this reply in this state. A nil reply means that the reply is
	// not known, and then a call is always possible: one that has no effect
	// returns the same state.
	Step(call history.Call, reply *history.Reply) (State, bool)
	// Key identifies the state: two states are the same if and only if their
	// keys are equal.
	Key() string
	// String describes the state to people.
	String() string
}

// Model is a sequential specification: what a correct object does if it is used
// by one client at a time.
type Model struct {
	// Name is for display.
	Name string
	// Actions are the actions that the states understand.
	Actions []history.Action
	// Init returns the initial state.
	Init func() State
	// Whole checks all keys together. Set it if operations on one key can depend
	// on another. Otherwise every key is an object of its own, which is much
	// faster to check.
	Whole bool
}

// Register returns the model of a register per key, with the actions Read, Write
// and CAS. Every register starts with the given value.
func Register(initial string) Model {
	return Model{
		Name:    "register",
		Actions: []history.Action{history.Read, history.Write, history.CAS},
		Init:    func() State { return cell{present: true, value: initial} },
	}
}

// KV returns the model of an empty key-value store with the actions Read, Write,
// CAS and Delete. A CAS on a key that has no value does nothing and says so.
func KV() Model {
	return Model{
		Name:    "key-value store",
		Actions: []history.Action{history.Read, history.Write, history.CAS, history.Delete},
		Init:    func() State { return cell{} },
	}
}

// cell is a value that may be absent.
type cell struct {
	present bool
	value   string
}

func (c cell) Step(call history.Call, reply *history.Reply) (State, bool) {
	switch call.Do {
	case history.Read:
		if reply == nil {
			return c, true
		}
		return c, reply.OK == c.present && (!c.present || reply.Value == c.value)
	case history.Write:
		return cell{present: true, value: call.Value}, true
	case history.CAS:
		swap := c.present && c.value == call.Old
		if reply != nil && reply.OK != swap {
			return nil, false
		}
		if swap {
			return cell{present: true, value: call.Value}, true
		}
		return c, true
	case history.Delete:
		return cell{}, reply == nil || reply.OK == c.present
	default:
		return nil, false
	}
}

func (c cell) Key() string {
	if !c.present {
		return "-"
	}
	return "+" + c.value
}

func (c cell) String() string {
	if !c.present {
		return "nothing"
	}
	return strconv.Quote(c.value)
}

// Queue returns the model of an empty first-in, first-out queue per key, with the
// actions Enqueue and Dequeue.
func Queue() Model {
	return Model{
		Name:    "queue",
		Actions: []history.Action{history.Enqueue, history.Dequeue},
		Init:    func() State { return queue(nil) },
	}
}

type queue []string

func (q queue) Step(call history.Call, reply *history.Reply) (State, bool) {
	switch call.Do {
	case history.Enqueue:
		// Clip, or two successors of one state would share memory.
		return append(slices.Clip(q), call.Value), true
	case history.Dequeue:
		if len(q) == 0 {
			return q, reply == nil || !reply.OK
		}
		return q[1:], reply == nil || reply.OK && reply.Value == q[0]
	default:
		return nil, false
	}
}

func (q queue) Key() string {
	var b []byte
	for _, v := range q {
		b = binary.AppendUvarint(b, uint64(len(v)))
		b = append(b, v...)
	}
	return string(b)
}

func (q queue) String() string {
	quoted := make([]string, len(q))
	for i, v := range q {
		quoted[i] = strconv.Quote(v)
	}
	return "[" + strings.Join(quoted, " ") + "]"
}

// Lock returns the model of a free lock per key, with the actions Acquire and
// Release. It is not reentrant: its holder cannot acquire it again.
func Lock() Model {
	return Model{
		Name:    "lock",
		Actions: []history.Action{history.Acquire, history.Release},
		Init:    func() State { return lock{} },
	}
}

type lock struct {
	held  bool
	owner string
}

func (l lock) Step(call history.Call, reply *history.Reply) (State, bool) {
	var ok bool
	next := l
	switch call.Do {
	case history.Acquire:
		if ok = !l.held; ok {
			next = lock{held: true, owner: call.Value}
		}
	case history.Release:
		if ok = l.held && l.owner == call.Value; ok {
			next = lock{}
		}
	default:
		return nil, false
	}
	return next, reply == nil || reply.OK == ok
}

func (l lock) Key() string {
	if !l.held {
		return "-"
	}
	return "+" + l.owner
}

func (l lock) String() string {
	if !l.held {
		return "free"
	}
	return "held by " + strconv.Quote(l.owner)
}
