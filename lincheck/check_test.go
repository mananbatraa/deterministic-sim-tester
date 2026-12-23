package lincheck

import (
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// ev is one event of a history written by hand: do begins an operation, the
// others end it.
type ev struct {
	op   string // name of the operation
	do   history.Call
	ok   *history.Reply
	info bool
	fail bool
}

func begin(op string, a history.Action, args ...string) ev {
	c := history.Call{Do: a, Key: "x"}
	if a == history.CAS {
		c.Old, args = args[0], args[1:]
	}
	if len(args) > 0 {
		c.Value = args[0]
	}
	return ev{op: op, do: c}
}

func done(op string) ev            { return ev{op: op, ok: &history.Reply{}} }
func value(op, v string) ev        { return ev{op: op, ok: &history.Reply{Value: v, OK: true}} }
func yes(op string) ev             { return ev{op: op, ok: &history.Reply{OK: true}} }
func info(op string) ev            { return ev{op: op, info: true} }
func fail(op string) ev            { return ev{op: op, fail: true} }
func on(key string, e ev) ev       { e.do.Key = key; return e }
func millis() func() time.Duration { return (&counter{}).next }
func ids(ops []history.Op) (out []int) {
	for _, o := range ops {
		out = append(out, o.ID)
	}
	return out
}

type counter struct{ t time.Duration }

func (c *counter) next() time.Duration { c.t += time.Millisecond; return c.t }

func write(t testing.TB, evs ...ev) history.History {
	t.Helper()
	rec := history.NewRecorder(millis())
	id := map[string]int{}
	for _, e := range evs {
		var err error
		switch {
		case e.do.Do != "":
			id[e.op] = rec.Invoke(0, e.do)
		case e.ok != nil:
			err = rec.OK(id[e.op], *e.ok)
		case e.info:
			err = rec.Info(id[e.op], "timeout")
		case e.fail:
			err = rec.Fail(id[e.op], "refused")
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return rec.History()
}

const (
	r = history.Read
	w = history.Write
	c = history.CAS
)

func TestKnownHistories(t *testing.T) {
	reg := Register("0")
	tests := []struct {
		name    string
		m       Model
		evs     []ev
		culprit int // -1 if linearizable
	}{
		{"empty", reg, nil, -1},
		{"initial value", reg, []ev{begin("a", r), value("a", "0")}, -1},
		{"wrong initial value", reg, []ev{begin("a", r), value("a", "1")}, 0},
		{"read your write", reg, []ev{begin("a", w, "1"), done("a"), begin("b", r), value("b", "1")}, -1},
		{"stale read", reg, []ev{begin("a", w, "1"), done("a"), begin("b", r), value("b", "0")}, 1},
		{"concurrent read sees either", reg, []ev{
			begin("w", w, "1"), begin("a", r), begin("b", r), value("a", "1"), value("b", "0"), done("w"),
		}, -1},
		{"new value, then old", reg, []ev{
			begin("w", w, "1"), begin("a", r), value("a", "1"), begin("b", r), value("b", "0"), done("w"),
		}, 2},
		{"value from the future", reg, []ev{begin("a", r), value("a", "1"), begin("w", w, "1"), done("w")}, 0},
		{"timed out write is seen", reg, []ev{begin("w", w, "1"), info("w"), begin("a", r), value("a", "1")}, -1},
		{"timed out write is not seen", reg, []ev{begin("w", w, "1"), info("w"), begin("a", r), value("a", "0")}, -1},
		{"timed out write takes effect late", reg, []ev{
			begin("w", w, "1"), info("w"), begin("a", r), value("a", "0"), begin("b", r), value("b", "1"),
		}, -1},
		{"timed out write happens only once", reg, []ev{
			begin("w", w, "1"), info("w"), begin("v", w, "2"), done("v"),
			begin("a", r), value("a", "1"), begin("b", r), value("b", "2"),
		}, 3},
		{"two timed out writes of one value", reg, []ev{
			begin("w", w, "1"), info("w"), begin("u", w, "1"), info("u"),
			begin("a", r), value("a", "1"), begin("v", w, "2"), done("v"), begin("b", r), value("b", "1"),
		}, -1},
		{"pending write is seen", reg, []ev{begin("w", w, "1"), begin("a", r), value("a", "1")}, -1},
		{"failed write is not seen", reg, []ev{begin("w", w, "1"), fail("w"), begin("a", r), value("a", "0")}, -1},
		{"failed write is seen", reg, []ev{begin("w", w, "1"), fail("w"), begin("a", r), value("a", "1")}, 1},
		{"one of two swaps wins", reg, []ev{
			begin("a", c, "0", "1"), begin("b", c, "0", "2"), done("a"), yes("b"),
		}, -1},
		{"both swaps win", reg, []ev{begin("a", c, "0", "1"), begin("b", c, "0", "2"), yes("a"), yes("b")}, 1},
		{"swap fails for no reason", reg, []ev{begin("a", c, "0", "1"), done("a")}, 0},
		{"unknown write explains a failed swap", reg, []ev{
			begin("w", w, "5"), info("w"), begin("a", c, "0", "1"), done("a"),
		}, -1},
		{"keys are independent", reg, []ev{
			on("y", begin("a", w, "1")), done("a"), begin("b", r), value("b", "0"),
			on("y", begin("c", r)), value("c", "1"),
		}, -1},

		{"nothing there", KV(), []ev{begin("a", r), done("a")}, -1},
		{"empty value is not nothing", KV(), []ev{begin("w", w, ""), done("w"), begin("a", r), done("a")}, 1},
		{"deleted", KV(), []ev{
			begin("w", w, "1"), done("w"), begin("d", history.Delete), yes("d"), begin("a", r), done("a"),
		}, -1},
		{"back from the dead", KV(), []ev{
			begin("w", w, "1"), done("w"), begin("d", history.Delete), yes("d"), begin("a", r), value("a", "1"),
		}, 2},
		{"swap on nothing", KV(), []ev{begin("a", c, "", "1"), yes("a")}, 0},

		{"first in, first out", Queue(), []ev{
			begin("a", history.Enqueue, "1"), done("a"), begin("b", history.Enqueue, "2"), done("b"),
			begin("c", history.Dequeue), value("c", "1"), begin("d", history.Dequeue), value("d", "2"),
			begin("e", history.Dequeue), done("e"),
		}, -1},
		{"last in, first out", Queue(), []ev{
			begin("a", history.Enqueue, "1"), done("a"), begin("b", history.Enqueue, "2"), done("b"),
			begin("c", history.Dequeue), value("c", "2"),
		}, 2},
		{"taken twice", Queue(), []ev{
			begin("a", history.Enqueue, "1"), done("a"),
			begin("c", history.Dequeue), begin("d", history.Dequeue), value("d", "1"), value("c", "1"),
		}, 1},

		{"lock changes hands", Lock(), []ev{
			begin("a", history.Acquire, "ann"), yes("a"), begin("b", history.Acquire, "bob"), done("b"),
			begin("c", history.Release, "ann"), yes("c"), begin("d", history.Acquire, "bob"), yes("d"),
		}, -1},
		{"two holders", Lock(), []ev{
			begin("a", history.Acquire, "ann"), yes("a"), begin("b", history.Acquire, "bob"), yes("b"),
		}, 1},
		{"released by another", Lock(), []ev{
			begin("a", history.Acquire, "ann"), yes("a"), begin("b", history.Release, "bob"), yes("b"),
		}, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := write(t, tt.evs...)
			compare(t, tt.m, h, true)
			res := check(t, tt.m, h, Options{})
			if tt.culprit < 0 {
				if res.Verdict != Linearizable || res.Err() != nil || res.Counterexample() != nil {
					t.Fatalf("%v: %v", res.Verdict, res.Err())
				}
				return
			}
			var ce *Counterexample
			if res.Verdict != Illegal || !errors.As(res.Err(), &ce) || ce != res.Counterexample() {
				t.Fatalf("%v: %v", res.Verdict, res.Err())
			}
			if ce.Culprit != h[tt.culprit] {
				t.Errorf("culprit is %v", &ce.Culprit)
			}
		})
	}
}

func TestExplain(t *testing.T) {
	h := write(t,
		begin("a", w, "1"), done("a"), begin("b", w, "2"), begin("p", w, "9"), done("b"),
		begin("c", r), value("c", "1"),
		// This is still going on when #3 returns, and cannot help it.
		begin("d", r), value("d", "2"),
	)
	ce := check(t, Register("0"), h, Options{}).Counterexample()
	if got, want := ce.Error(), `register "x" is not linearizable: no order explains #3 c0 [6ms, 7ms] read(x) = "1"`; got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	want := `register "x" is not linearizable.
No order explains the reply to
  #3 c0 [6ms, 7ms] read(x) = "1"
The longest order that is possible:
  #0 c0 [1ms, 2ms] write(x, "1")
  #1 c0 [3ms, 5ms] write(x, "2")
The state is then "2", #3 has to be next, and none of these can be:
  #3 c0 [6ms, 7ms] read(x) = "1"
`
	if got := ce.Explain(); got != want {
		t.Errorf("got\n%s", got)
	}
	if got := ids(ce.Ops); !reflect.DeepEqual(got, []int{0, 1, 2, 3}) || !ce.Ops[2].Pending() {
		t.Errorf("operations %v", ce.Ops)
	}

	var evs []ev
	for range 20 {
		evs = append(evs, begin("a", w, "1"), done("a"))
	}
	evs = append(evs, begin("b", r), value("b", "2"))
	text := check(t, Register("0"), write(t, evs...), Options{}).Counterexample().Explain()
	if !strings.Contains(text, "... 8 more ...\n  #8 ") || strings.Contains(text, "#7 ") {
		t.Errorf("a long order is not cut:\n%s", text)
	}
	text = check(t, Register("0"), write(t, begin("b", r), value("b", "2")), Options{}).Counterexample().Explain()
	if !strings.Contains(text, "There is no way to begin.") {
		t.Errorf("no order:\n%s", text)
	}
}

// The best attempt has no unknown operation that it does not need, even if the
// search first finds one that has.
func TestExplainUsesFewUnknownOperations(t *testing.T) {
	h := write(t,
		begin("u", w, "0"), info("u"),
		begin("q", w, "2"), begin("p", c, "0", "1"), yes("p"), done("q"), // q, u, p or p, q
		begin("z", r), value("z", "no"),
	)
	ce := check(t, Register("0"), h, Options{}).Counterexample()
	if !reflect.DeepEqual(ce.Order, []int{2, 1}) || ce.State != `"2"` {
		t.Errorf("order %v, state %s", ce.Order, ce.State)
	}
}

// The culprit can be concurrent with the operation that has to be next: here
// the failed swap a would have had to succeed, so that b could fail.
func TestCulpritIsNotNext(t *testing.T) {
	h := write(t, begin("a", c, "0", "1"), begin("b", c, "0", "2"), done("b"), done("a"))
	ce := check(t, Register("0"), h, Options{}).Counterexample()
	if ce.Culprit.ID != 0 || ce.Next != 1 || !reflect.DeepEqual(ce.Stuck, []int{0, 1}) {
		t.Errorf("culprit %d, next %d, stuck %v", ce.Culprit.ID, ce.Next, ce.Stuck)
	}
}

// The violation that shows first is the one to look at, whatever its key.
func TestCounterexampleIsTheEarliest(t *testing.T) {
	h := write(t,
		on("b", begin("a", r)), value("a", "7"),
		on("a", begin("b", r)), value("b", "8"),
		on("c", begin("c", r)), value("c", "0"),
	)
	res := check(t, Register("0"), h, Options{})
	if ce := res.Counterexample(); ce.Key != "b" || ce.Culprit.ID != 0 {
		t.Errorf("got %v", ce)
	}
	var keys []string
	var verdicts []Verdict
	for _, p := range res.Parts {
		keys, verdicts = append(keys, p.Key), append(verdicts, p.Verdict)
	}
	if !reflect.DeepEqual(keys, []string{"a", "b", "c"}) || !reflect.DeepEqual(verdicts, []Verdict{Illegal, Illegal, Linearizable}) {
		t.Errorf("parts %q %v", keys, verdicts)
	}
}

func TestErrors(t *testing.T) {
	good := write(t, begin("a", r), value("a", "0"))
	bad := write(t, begin("a", r), value("a", "0"))
	bad[0].ID = 3
	for name, tt := range map[string]struct {
		m    Model
		h    history.History
		o    Options
		want string
	}{
		"invalid history": {Register("0"), bad, Options{}, "its ID is 3"},
		"unknown action":  {Queue(), good, Options{}, `a queue cannot "read" (operation 0)`},
		"negative budget": {Register("0"), good, Options{MaxSteps: -1}, "MaxSteps is -1"},
		"no model":        {Model{}, good, Options{}, "no Init"},
	} {
		if _, err := Check(tt.m, tt.h, tt.o); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestBudget(t *testing.T) {
	h := generate(Register("0"), rng.New(1), shape{ops: 60, clients: 4, keys: 1, values: 3})
	full := check(t, Register("0"), h, Options{}).Parts[0].Steps
	if full < 60 {
		t.Fatalf("only %d steps", full)
	}
	exact := check(t, Register("0"), h, Options{MaxSteps: full})
	if exact.Verdict != Linearizable {
		t.Errorf("%v with just enough steps", exact.Verdict)
	}
	short := check(t, Register("0"), h, Options{MaxSteps: full - 1})
	if short.Verdict != Unknown || !errors.Is(short.Err(), ErrBudget) || short.Parts[0].Order != nil || short.Counterexample() != nil {
		t.Errorf("%v, %v with one step too few", short.Verdict, short.Err())
	}

	// A violation beats a part without a verdict.
	h = write(t,
		on("a", begin("a", r)), value("a", "0"), on("a", begin("b", r)), value("b", "0"),
		on("b", begin("c", r)), value("c", "1"),
	)
	res := check(t, Register("0"), h, Options{MaxSteps: 2})
	if res.Verdict != Illegal || res.Parts[0].Verdict != Linearizable {
		t.Errorf("%v %v", res.Verdict, res.Parts)
	}
	h = write(t,
		on("b", begin("c", r)), value("c", "1"),
		on("a", begin("a", w, "1")), on("a", begin("b", r)), on("a", begin("d", r)), value("b", "1"), value("d", "0"), done("a"),
	)
	res = check(t, Register("0"), h, Options{MaxSteps: 3})
	if res.Verdict != Illegal || res.Parts[0].Verdict != Unknown {
		t.Errorf("%v %v", res.Verdict, res.Parts)
	}
}

// With a budget that is enough to find the violation but not to find where it
// begins, the counterexample is still true and says what it is.
func TestLateCounterexample(t *testing.T) {
	for _, m := range []Model{Queue(), Lock()} {
		late := 0
		for seed := range uint64(1000) {
			rnd := rng.New(seed).Fork("late")
			h, _ := corrupt(rnd, generate(m, rnd, shape{ops: 14, clients: 7, keys: 1, values: 2, lost: 0.1}), 2)
			full := check(t, m, h, Options{})
			if full.Verdict != Illegal {
				continue
			}
			tight := check(t, m, h, Options{MaxSteps: full.Parts[0].Steps})
			if tight.Verdict != Illegal {
				t.Fatalf("%s, seed %d: %v", m.Name, seed, tight.Verdict)
			}
			a, b := full.Counterexample(), tight.Counterexample()
			if a.Late {
				t.Fatalf("%s, seed %d: late with a full budget", m.Name, seed)
			}
			if !b.Late {
				if !reflect.DeepEqual(a, b) {
					t.Fatalf("%s, seed %d: the budget changed the explanation", m.Name, seed)
				}
				continue
			}
			late++
			if b.Culprit.Return.Pos < a.Culprit.Return.Pos || !strings.Contains(b.Explain(), "budget ran out") {
				t.Fatalf("%s, seed %d: %s\nis earlier than\n%s", m.Name, seed, b.Explain(), a.Explain())
			}
		}
		t.Logf("%s: %d late", m.Name, late)
		if late == 0 {
			t.Errorf("%s: no budget was too small, so this tests nothing", m.Name)
		}
	}
}

func TestCheckIsDeterministicAndPure(t *testing.T) {
	for _, m := range models() {
		for seed := range uint64(50) {
			rnd := rng.New(seed).Fork("pure")
			h, _ := corrupt(rnd, generate(m, rnd, shape{ops: 30, clients: 4, keys: 3, values: 3, lost: 0.05}), 3)
			before := append(history.History(nil), h...)
			a, b := check(t, m, h, Options{}), check(t, m, h, Options{})
			if !reflect.DeepEqual(a, b) {
				t.Fatalf("%s, seed %d: two answers", m.Name, seed)
			}
			if !reflect.DeepEqual(h, before) {
				t.Fatalf("%s, seed %d: the history changed", m.Name, seed)
			}
		}
	}
}

// The rules for unknown operations are there to save work. Without one of them
// these histories take many times as many steps, or do not end.
func TestSearchStaysSmall(t *testing.T) {
	useless := []ev{} // unknown reads, which change nothing
	twins := []ev{}   // equal unknown writes
	for range 30 {
		useless = append(useless, begin("u", r), info("u"))
		twins = append(twins, begin("u", w, "1"), info("u"))
	}
	distinct := []ev{} // unknown writes, any of which may explain the same swap
	for i := range 12 {
		distinct = append(distinct, begin("u", w, string(rune('a'+i))), info("u"))
	}
	impossible := []ev{begin("z", r), value("z", "no")}
	for name, tt := range map[string]struct {
		evs []ev
		max int
	}{
		"useless":  {append(useless, impossible...), 2},
		"twins":    {append(twins, impossible...), 4},
		"distinct": {append(distinct, impossible...), 160},
	} {
		res := check(t, Register("0"), write(t, tt.evs...), Options{})
		if res.Verdict != Illegal || res.Parts[0].Steps > tt.max {
			t.Errorf("%s: %v after %d steps, want at most %d", name, res.Verdict, res.Parts[0].Steps, tt.max)
		}
		t.Logf("%s: %d steps", name, res.Parts[0].Steps)
	}
}

// Several unknown operations in a row can be needed at once, and the evidence
// names the right ones.
func TestChainOfUnknownOperations(t *testing.T) {
	for _, last := range []string{"e", "f", "g"} {
		h := write(t,
			begin("1", c, "0", "a"), info("1"), begin("2", c, "a", "b"), info("2"), begin("3", c, "b", "d"), info("3"),
			begin("4", c, "d", "e"), info("4"), begin("5", c, "d", "f"), info("5"), begin("6", c, "d", "g"), info("6"),
			begin("r", r), value("r", last),
		)
		compare(t, Register("0"), h, true)
		order := check(t, Register("0"), h, Options{}).Parts[0].Order
		if want := []int{0, 1, 2, 3 + int(last[0]-'e'), 6}; !reflect.DeepEqual(order, want) {
			t.Errorf("%s: order %v, want %v", last, order, want)
		}
	}
}

// A long history needs time and memory in proportion to its length.
func TestLongHistory(t *testing.T) {
	m := Register("0")
	h := generate(m, rng.New(3), shape{ops: 50_000, clients: 5, keys: 1, values: 100, lost: 0.0002})
	res := check(t, m, h, Options{})
	if res.Verdict != Linearizable || res.Parts[0].Steps > 20*len(h) {
		t.Errorf("%v after %d steps", res.Verdict, res.Parts[0].Steps)
	}
	if err := verifyOrder(m, byKey(h)["k0"], res.Parts[0].Order); err != nil {
		t.Error(err)
	}
}

func TestVerdictNames(t *testing.T) {
	if Linearizable.String() != "linearizable" || Illegal.String() != "not linearizable" || Unknown.String() != "unknown" {
		t.Error("wrong names")
	}
}

func BenchmarkCheck(b *testing.B) {
	for _, bb := range []struct {
		name string
		sh   shape
	}{
		{"10k-ops", shape{ops: 10_000, clients: 5, keys: 10, values: 100}},
		{"10k-ops-with-timeouts", shape{ops: 10_000, clients: 5, keys: 100, values: 100, lost: 0.02}},
	} {
		b.Run(bb.name, func(b *testing.B) {
			h := generate(Register("0"), rng.New(1), bb.sh)
			b.ReportAllocs()
			for b.Loop() {
				if res := check(b, Register("0"), h, Options{}); res.Verdict != Linearizable {
					b.Fatal(res.Verdict)
				}
			}
			b.ReportMetric(float64(b.N*len(h))/b.Elapsed().Seconds(), "ops/s")
		})
	}
}
