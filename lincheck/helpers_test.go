package lincheck

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/anishathalye/porcupine"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// ref is a second implementation of all models, written without a look at the
// first: it computes replies where a State only judges them. One value is one
// object.
type ref struct {
	kind string
	full bool
	val  string
	q    []string
}

func newRef(m Model) ref {
	if m.Name == "register" {
		return ref{kind: m.Name, full: true, val: "0"}
	}
	return ref{kind: m.Name}
}

func (r ref) apply(c history.Call) (ref, history.Reply) {
	yes := history.Reply{OK: true}
	no := history.Reply{}
	switch c.Do {
	case history.Read:
		return r, history.Reply{Value: r.val, OK: r.full}
	case history.Write:
		r.full, r.val = true, c.Value
		return r, no
	case history.CAS:
		if !r.full || r.val != c.Old {
			return r, no
		}
		r.val = c.Value
		return r, yes
	case history.Delete:
		was := r.full
		r.full, r.val = false, ""
		return r, history.Reply{OK: was}
	case history.Enqueue:
		q := make([]string, 0, len(r.q)+1)
		r.q = append(append(q, r.q...), c.Value)
		return r, no
	case history.Dequeue:
		if len(r.q) == 0 {
			return r, no
		}
		v := r.q[0]
		r.q = r.q[1:]
		return r, history.Reply{Value: v, OK: true}
	case history.Acquire:
		if r.full {
			return r, no
		}
		r.full, r.val = true, c.Value
		return r, yes
	case history.Release:
		if !r.full || r.val != c.Value {
			return r, no
		}
		r.full, r.val = false, ""
		return r, yes
	}
	panic("unknown action " + c.Do)
}

func (r ref) equal(o ref) bool {
	return r.full == o.full && r.val == o.val && slices.Equal(r.q, o.q)
}

// accepts applies a known operation and reports whether the reply was right.
func (r ref) accepts(o *history.Op) (ref, bool) {
	next, reply := r.apply(o.Call)
	return next, reply == o.Reply
}

func models() []Model { return []Model{Register("0"), KV(), Queue(), Lock()} }

// byKey splits a history like Check, and leaves failed operations out.
func byKey(h history.History) map[string][]*history.Op {
	out := map[string][]*history.Op{}
	for i := range h {
		if h[i].Outcome != history.Fail {
			out[h[i].Call.Key] = append(out[h[i].Call.Key], &h[i])
		}
	}
	return out
}

// bruteForce tries every order of the operations on one object, with no cleverness
// at all. Position limit has the same meaning as in newSearch.
func bruteForce(m Model, ops []*history.Op, limit int) bool {
	var known, unknown []*history.Op
	for _, o := range ops {
		switch {
		case o.Outcome == history.Fail || o.Invoke.Pos > limit:
		case o.Outcome == history.OK && o.Return.Pos <= limit:
			known = append(known, o)
		default:
			unknown = append(unknown, o)
		}
	}
	return tryAll(newRef(m), known, unknown)
}

func tryAll(state ref, known, unknown []*history.Op) bool {
	if len(known) == 0 {
		return true
	}
	first := math.MaxInt // no operation invoked after this can be next
	for _, o := range known {
		first = min(first, o.Return.Pos)
	}
	without := func(ops []*history.Op, i int) []*history.Op {
		return slices.Concat(ops[:i], ops[i+1:])
	}
	for i, o := range known {
		if o.Invoke.Pos > first {
			continue
		}
		if next, ok := state.accepts(o); ok && tryAll(next, without(known, i), unknown) {
			return true
		}
	}
	for i, o := range unknown {
		if o.Invoke.Pos > first {
			continue
		}
		if next, _ := state.apply(o.Call); tryAll(next, known, without(unknown, i)) {
			return true
		}
	}
	return false
}

// askPorcupine checks a history with another checker.
func askPorcupine(m Model, h history.History) bool {
	pm := porcupine.Model{
		Init: func() any { return newRef(m) },
		Step: func(state, input, output any) (bool, any) {
			op := input.(*history.Op)
			if output == nil {
				next, _ := state.(ref).apply(op.Call)
				return true, next
			}
			next, ok := state.(ref).accepts(op)
			return ok, next
		},
		Equal: func(a, b any) bool { return a.(ref).equal(b.(ref)) },
	}
	for _, ops := range byKey(h) {
		var in []porcupine.Operation
		for _, o := range ops {
			p := porcupine.Operation{ClientId: o.Process, Input: o, Call: int64(o.Invoke.Pos), Output: true, Return: int64(o.Return.Pos)}
			if o.Outcome == history.Info {
				p.Output, p.Return = nil, math.MaxInt64
			}
			in = append(in, p)
		}
		if !porcupine.CheckOperations(pm, in) {
			return false
		}
	}
	return true
}

// verifyOrder checks the evidence for a linearizable part without a search.
func verifyOrder(m Model, ops []*history.Op, order []int) error {
	byID := map[int]*history.Op{}
	missing := 0
	for _, o := range ops {
		byID[o.ID] = o
		if o.Outcome == history.OK {
			missing++
		}
	}
	state := newRef(m)
	latest := 0 // invocation among those in order so far
	for _, id := range order {
		o := byID[id]
		if o == nil {
			return fmt.Errorf("operation %d is not there, or twice in the order", id)
		}
		delete(byID, id)
		if o.Outcome != history.OK {
			latest = max(latest, o.Invoke.Pos)
			state, _ = state.apply(o.Call)
			continue
		}
		missing--
		if o.Return.Pos < latest {
			return fmt.Errorf("operation %d comes too late", id)
		}
		latest = max(latest, o.Invoke.Pos)
		next, ok := state.accepts(o)
		if !ok {
			return fmt.Errorf("operation %d gets the wrong reply", id)
		}
		state = next
	}
	if missing != 0 {
		return fmt.Errorf("%d operations are missing", missing)
	}
	return nil
}

// shape says what random histories look like.
type shape struct {
	ops, clients, keys, values int
	lost                       float64 // probability of an unknown outcome
	fail                       float64
}

// generate runs random clients against a correct object. Every operation takes
// effect at one moment between its invocation and its return, or, if the client
// gives up, at any later time or never. The history is linearizable.
func generate(m Model, r *rng.Rand, sh shape) history.History {
	var now time.Duration
	rec := history.NewRecorder(func() time.Duration { return now })
	type inflight struct {
		id, client int
		call       history.Call
		reply      *history.Reply
		orphan     bool
	}
	objects := map[string]ref{}
	var open []*inflight
	busy := make([]bool, sh.clients)
	check := func(err error) {
		if err != nil {
			panic(err)
		}
	}
	effect := func(f *inflight) {
		o, ok := objects[f.call.Key]
		if !ok {
			o = newRef(m)
		}
		next, reply := o.apply(f.call)
		objects[f.call.Key], f.reply = next, &reply
	}
	drop := func(i int) { open = slices.Delete(open, i, i+1) }
	for invoked := 0; invoked < sh.ops || slices.Contains(busy, true); {
		now += r.Duration(0, time.Millisecond)
		if c := r.Intn(sh.clients); invoked < sh.ops && !busy[c] && r.Chance(0.6) {
			value := func() string { return fmt.Sprint(r.Intn(sh.values)) }
			call := history.Call{Do: rng.Pick(r, m.Actions), Key: fmt.Sprint("k", r.Intn(sh.keys))}
			switch call.Do {
			case history.Read, history.Delete, history.Dequeue:
			case history.CAS:
				call.Old, call.Value = value(), value()
			default:
				call.Value = value()
			}
			busy[c] = true
			open = append(open, &inflight{id: rec.Invoke(c, call), client: c, call: call})
			invoked++
			continue
		}
		if len(open) == 0 {
			continue
		}
		i := r.Intn(len(open))
		f := open[i]
		switch {
		case f.orphan:
			effect(f)
			drop(i)
		case r.Chance(sh.lost):
			busy[f.client] = false
			check(rec.Info(f.id, "timeout"))
			f.orphan = true
			if f.reply != nil {
				drop(i)
			}
		case f.reply == nil && r.Chance(sh.fail):
			busy[f.client] = false
			check(rec.Fail(f.id, "refused"))
			drop(i)
		case f.reply == nil:
			effect(f)
		default:
			busy[f.client] = false
			check(rec.OK(f.id, *f.reply))
			drop(i)
		}
	}
	return rec.History()
}

// corrupt changes the reply of one random operation. The result may be
// linearizable all the same. It reports false if there is nothing to change.
func corrupt(r *rng.Rand, h history.History, values int) (history.History, bool) {
	var can []int
	for i := range h {
		if h[i].Outcome == history.OK && h[i].Call.Do != history.Write && h[i].Call.Do != history.Enqueue {
			can = append(can, i)
		}
	}
	if len(can) == 0 {
		return h, false
	}
	h = slices.Clone(h)
	o := &h[rng.Pick(r, can)]
	takes := o.Call.Do == history.Read || o.Call.Do == history.Dequeue
	if !takes || r.Chance(0.2) {
		o.Reply.OK = !o.Reply.OK
	}
	switch {
	case takes && o.Reply.OK:
		o.Reply.Value = fmt.Sprint(r.Intn(values))
	default:
		o.Reply.Value = ""
	}
	return h, true
}

func check(t testing.TB, m Model, h history.History, o Options) Result {
	t.Helper()
	res, err := Check(m, h, o)
	if err != nil {
		t.Fatalf("%v\n%v", err, h)
	}
	return res
}
