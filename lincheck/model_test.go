package lincheck

import (
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// Every model agrees with the reference on every reply, right and wrong, and
// tells states apart exactly when they differ.
func TestModelsAgreeWithReference(t *testing.T) {
	for _, m := range models() {
		type pair struct {
			s State
			r ref
		}
		r := rng.New(7).Fork(m.Name)
		seen := []pair{{m.Init(), newRef(m)}}
		for range 400 {
			p := rng.Pick(r, seen)
			v := func() string { return rng.Pick(r, []string{"", "0", "1", "-", "+0"}) }
			call := history.Call{Do: rng.Pick(r, m.Actions), Value: v(), Old: v()}
			before := p.s.Key()
			next, reply := p.r.apply(call)
			s, ok := p.s.Step(call, &reply)
			if !ok {
				t.Fatalf("%s: %v in %v refuses %+v", m.Name, call, p.s, reply)
			}
			blind, ok := p.s.Step(call, nil)
			if !ok || blind.Key() != s.Key() {
				t.Fatalf("%s: %v in %v depends on whether the reply is known", m.Name, call, p.s)
			}
			if call.Do != history.Write && call.Do != history.Enqueue {
				wrong := reply
				wrong.OK = !wrong.OK
				if _, ok := p.s.Step(call, &wrong); ok {
					t.Fatalf("%s: %v in %v accepts %+v", m.Name, call, p.s, wrong)
				}
				if reply.OK && (call.Do == history.Read || call.Do == history.Dequeue) {
					wrong := reply
					wrong.Value += "?"
					if _, ok := p.s.Step(call, &wrong); ok {
						t.Fatalf("%s: %v in %v accepts %+v", m.Name, call, p.s, wrong)
					}
				}
			}
			if p.s.Key() != before {
				t.Fatalf("%s: %v changed its state in place", m.Name, call)
			}
			seen = append(seen, pair{s, next})
		}
		for _, a := range seen {
			for _, b := range seen {
				if (a.s.Key() == b.s.Key()) != a.r.equal(b.r) {
					t.Fatalf("%s: keys %q and %q for %+v and %+v", m.Name, a.s.Key(), b.s.Key(), a.r, b.r)
				}
			}
		}
	}
}

// Values can hold anything, so a key must say where each one ends.
func TestQueueKeysDoNotCollide(t *testing.T) {
	seen := map[string]queue{}
	for _, q := range []queue{nil, {""}, {"", ""}, {"\x00"}, {"\x01"}, {"a", "b"}, {"ab"}, {"a\x01b"}, {"", "a"}, {"a", ""}} {
		if other, ok := seen[q.Key()]; ok {
			t.Errorf("%v and %v have the same key", q, other)
		}
		seen[q.Key()] = q
	}
}

func TestStatesRefuseForeignActions(t *testing.T) {
	for _, m := range models() {
		if _, ok := m.Init().Step(history.Call{Do: "dance"}, nil); ok {
			t.Errorf("a %s can dance", m.Name)
		}
	}
}

func TestStateStrings(t *testing.T) {
	step := func(m Model, calls ...history.Call) string {
		s := m.Init()
		for _, c := range calls {
			s, _ = s.Step(c, nil)
		}
		return s.String()
	}
	for got, want := range map[string]string{
		step(Register("0")): `"0"`,
		step(KV()):          "nothing",
		step(Queue()):       "[]",
		step(Queue(), history.Call{Do: history.Enqueue, Value: "a"}, history.Call{Do: history.Enqueue, Value: "b c"}): `["a" "b c"]`,
		step(Lock()): "free",
		step(Lock(), history.Call{Do: history.Acquire, Value: "ann"}): `held by "ann"`,
	} {
		if got != want {
			t.Errorf("got %s, want %s", got, want)
		}
	}
}
