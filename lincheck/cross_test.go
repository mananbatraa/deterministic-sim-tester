package lincheck

import (
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// compare checks one history in every way there is and returns the verdict.
func compare(t testing.TB, m Model, h history.History, brute bool) Verdict {
	t.Helper()
	res := check(t, m, h, Options{})
	if res.Verdict == Unknown {
		t.Fatalf("%s: no verdict\n%v", m.Name, h)
	}
	if p := askPorcupine(m, h); p != (res.Verdict == Linearizable) {
		t.Fatalf("%s: verdict %v, porcupine says %t\n%v", m.Name, res.Verdict, p, h)
	}
	parts := byKey(h)
	for _, p := range res.Parts {
		ops := parts[p.Key]
		if brute {
			if b := bruteForce(m, ops, noLimit); b != (p.Verdict == Linearizable) {
				t.Fatalf("%s %s: verdict %v, brute force says %t\n%v", m.Name, p.Key, p.Verdict, b, h)
			}
		}
		if p.Verdict == Linearizable {
			if err := verifyOrder(m, ops, p.Order); err != nil || p.Counterexample != nil {
				t.Fatalf("%s %s: order %v: %v\n%v", m.Name, p.Key, p.Order, err, h)
			}
			continue
		}
		verifyCounterexample(t, m, p, ops, brute)
	}
	return res.Verdict
}

// verifyCounterexample checks every claim that a counterexample makes.
func verifyCounterexample(t testing.TB, m Model, p Part, ops []*history.Op, brute bool) {
	t.Helper()
	c := p.Counterexample
	bad := func(format string, args ...any) {
		t.Helper()
		t.Fatalf("%s: %s\n%s\n%v", m.Name, fmt.Sprintf(format, args...), c.Explain(), c.Ops)
	}
	if c.Late || c.Key != p.Key || c.Model != m.Name || p.Order != nil {
		bad("fields are wrong: %+v", c)
	}
	at := c.Culprit.Return.Pos
	if brute {
		if bruteForce(m, ops, at) {
			bad("the history up to the culprit is fine")
		}
		if !bruteForce(m, ops, at-1) {
			bad("the culprit is not the first")
		}
	}

	byID := map[int]*history.Op{}
	for i := range c.Ops {
		byID[c.Ops[i].ID] = &c.Ops[i]
	}
	var want []history.Op
	for _, o := range ops {
		if o.Invoke.Pos <= at {
			o := *o
			if o.Return.Pos > at {
				o.Outcome, o.Reply, o.Note, o.Return = history.Info, history.Reply{}, "", history.Moment{}
			}
			want = append(want, o)
		}
	}
	if !reflect.DeepEqual(c.Ops, want) {
		bad("the operations are wrong")
	}

	// Replay the order. It must keep the rules, and everything that is over
	// before Next returns must be in it.
	next := byID[c.Next]
	if next == nil || next.Outcome != history.OK {
		bad("Next is wrong")
	}
	state := newRef(m)
	done := map[int]bool{}
	for i, id := range c.Order {
		o := byID[id]
		if o == nil || done[id] {
			bad("operation %d is not there or used twice", id)
		}
		for _, other := range c.Ops {
			if other.Before(o) && !slices.Contains(c.Order[:i], other.ID) {
				bad("operation %d comes before %d", id, other.ID)
			}
		}
		done[id] = true
		after, ok := state.accepts(o)
		if o.Outcome == history.OK && !ok {
			bad("operation %d gets the wrong reply", id)
		}
		state = after
	}
	var stuck []int
	for i := range c.Ops {
		o := &c.Ops[i]
		if o.Outcome != history.OK || done[o.ID] || o.Invoke.Pos > next.Return.Pos {
			continue
		}
		if o.Return.Pos < next.Return.Pos {
			bad("operation %d is missing and returned before %d", o.ID, c.Next)
		}
		stuck = append(stuck, o.ID)
		if _, ok := state.accepts(o); ok {
			bad("operation %d could be next", o.ID)
		}
	}
	if !slices.Equal(stuck, c.Stuck) || !slices.Contains(stuck, c.Next) {
		bad("stuck should be %v", stuck)
	}
}

func TestSmallHistoriesAgainstBruteForce(t *testing.T) {
	const runs = 6000
	for _, m := range models() {
		t.Run(m.Name, func(t *testing.T) {
			t.Parallel()
			count := map[Verdict]int{}
			for seed := range uint64(runs) {
				r := rng.New(seed).Fork("small")
				sh := shape{ops: 1 + r.Intn(7), clients: 1 + r.Intn(4), keys: 1 + r.Intn(2), values: 1 + r.Intn(3)}
				if r.Chance(0.6) {
					sh.lost, sh.fail = 0.25, 0.1
				}
				h := generate(m, r, sh)
				if v := compare(t, m, h, true); v != Linearizable {
					t.Fatalf("seed %d: a correct object is %v\n%v", seed, v, h)
				}
				for range 1 + r.Intn(2) {
					h, _ = corrupt(r, h, sh.values)
				}
				count[compare(t, m, h, true)]++
			}
			t.Logf("after a change %v", count)
			if count[Illegal] < runs/10 || count[Linearizable] < runs/10 {
				t.Errorf("verdicts are one-sided: %v", count)
			}
		})
	}
}

func TestLargerHistoriesAgainstPorcupine(t *testing.T) {
	const runs = 400
	for _, m := range models() {
		t.Run(m.Name, func(t *testing.T) {
			t.Parallel()
			count := map[Verdict]int{}
			for seed := range uint64(runs) {
				r := rng.New(seed).Fork("large")
				sh := shape{ops: 20 + r.Intn(80), clients: 2 + r.Intn(5), keys: 1 + r.Intn(4), values: 2 + r.Intn(5), fail: 0.02}
				if r.Chance(0.5) {
					sh.lost = 0.02
				}
				if m.Name == "queue" { // a queue remembers everything, which makes it hard
					sh.ops, sh.clients = 20+r.Intn(20), 2+r.Intn(3)
				}
				h := generate(m, r, sh)
				if v := compare(t, m, h, false); v != Linearizable {
					t.Fatalf("seed %d: a correct object is %v\n%v", seed, v, h)
				}
				h, _ = corrupt(r, h, sh.values)
				count[compare(t, m, h, false)]++
			}
			t.Logf("after a change %v", count)
			if count[Illegal] < runs/10 || count[Linearizable] < runs/100 {
				t.Errorf("verdicts are one-sided: %v", count)
			}
		})
	}
}

// whole is the state of several objects at once, without partitioning.
type whole struct {
	m    Model
	keys []string
	at   []State
}

func (w whole) Step(c history.Call, reply *history.Reply) (State, bool) {
	i, found := slices.BinarySearch(w.keys, c.Key)
	keys, at := w.keys, slices.Clone(w.at)
	if !found {
		keys, at = slices.Insert(slices.Clone(keys), i, c.Key), slices.Insert(at, i, w.m.Init())
	}
	next, ok := at[i].Step(c, reply)
	at[i] = next
	return whole{w.m, keys, at}, ok
}

func (w whole) Key() string {
	s := ""
	for i, k := range w.keys {
		if w.at[i].Key() != w.m.Init().Key() {
			s += fmt.Sprintf("%q=%q;", k, w.at[i].Key())
		}
	}
	return s
}

func (w whole) String() string { return w.Key() }

// Checking every key on its own gives the same verdict as checking them
// together, and the same culprit.
func TestPartitioningChangesNothing(t *testing.T) {
	count := map[Verdict]int{}
	for _, m := range models() {
		together := Model{Name: m.Name, Actions: m.Actions, Whole: true, Init: func() State { return whole{m: m} }}
		for seed := range uint64(400) {
			r := rng.New(seed).Fork("whole")
			h := generate(m, r, shape{ops: 15, clients: 3, keys: 3, values: 3, lost: 0.05, fail: 0.02})
			if r.Chance(0.7) {
				h, _ = corrupt(r, h, 3)
			}
			split, one := check(t, m, h, Options{}), check(t, together, h, Options{})
			if split.Verdict != one.Verdict || len(one.Parts) != 1 || one.Parts[0].Key != "" {
				t.Fatalf("%s, seed %d: %v in parts, %v together\n%v", m.Name, seed, split.Verdict, one.Verdict, h)
			}
			if split.Verdict == Illegal {
				if a, b := split.Counterexample().Culprit, one.Counterexample().Culprit; a != b {
					t.Fatalf("%s, seed %d: culprits %v and %v\n%v", m.Name, seed, &a, &b, h)
				}
			}
			count[split.Verdict]++
		}
	}
	if count[Illegal] < 200 || count[Linearizable] < 200 {
		t.Errorf("verdicts are one-sided: %v", count)
	}
}

// Many timeouts are the hard case: this is what the rules for unknown
// operations are for. Queues are harder than the rest: their state is the order of
// everything in them, so few ways to get somewhere are ever the same.
func TestManyUnknownOperations(t *testing.T) {
	worst := 0
	for _, m := range models() {
		for seed := range uint64(60) {
			r := rng.New(seed).Fork("unknown")
			sh := shape{ops: 120, clients: 5, keys: 1, values: 3, lost: 0.12}
			if m.Name == "queue" {
				sh = shape{ops: 60, clients: 3, keys: 1, values: 1000, lost: 0.03}
			}
			h := generate(m, r, sh)
			for _, corrupted := range []bool{false, true} {
				if corrupted {
					h, _ = corrupt(r, h, 3)
				}
				res := check(t, m, h, Options{})
				if res.Verdict == Unknown || !corrupted && res.Verdict != Linearizable {
					t.Errorf("%s, seed %d: %v", m.Name, seed, res.Verdict)
				}
				worst = max(worst, res.Parts[0].Steps)
			}
		}
	}
	t.Logf("at most %d steps", worst)
}

// historyFrom turns arbitrary bytes into a valid history: each byte invokes,
// answers or abandons something.
func historyFrom(m Model, data []byte, maxOps int) history.History {
	rec := history.NewRecorder(func() time.Duration { return 0 })
	var open []int
	for i := 0; i+1 < len(data); i += 2 {
		a, b := int(data[i]), int(data[i+1])
		if len(open) == 0 || a%3 == 0 {
			if rec.Len() == maxOps {
				break
			}
			open = append(open, rec.Invoke(0, history.Call{
				Do: m.Actions[a/3%len(m.Actions)], Value: fmt.Sprint(b % 3), Old: fmt.Sprint(b / 3 % 3),
			}))
			continue
		}
		at := a / 3 % len(open)
		id := open[at]
		open = slices.Delete(open, at, at+1)
		var err error
		if b%5 == 4 {
			err = rec.Info(id, "")
		} else {
			err = rec.OK(id, history.Reply{Value: fmt.Sprint(b % 3), OK: b%5 < 3})
		}
		if err != nil {
			panic(err)
		}
	}
	h := rec.History()
	// Give replies the one form that ref uses for them.
	for i := range h {
		o := &h[i]
		switch o.Call.Do {
		case history.Read, history.Dequeue:
			if !o.Reply.OK {
				o.Reply.Value = ""
			}
		case history.Write, history.Enqueue:
			o.Reply = history.Reply{}
		default:
			o.Reply.Value = ""
		}
	}
	return h
}

func FuzzCheck(f *testing.F) {
	for seed := range uint64(8) {
		b := make([]byte, 24)
		if _, err := rng.New(seed).Read(b); err != nil {
			f.Fatal(err)
		}
		f.Add(uint8(seed), b)
	}
	f.Fuzz(func(t *testing.T, model uint8, data []byte) {
		all := models()
		m := all[int(model)%len(all)]
		compare(t, m, historyFrom(m, data, 7), true)
	})
}
