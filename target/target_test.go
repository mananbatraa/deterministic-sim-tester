package target

import (
	"bytes"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/lincheck"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// beeper sends its peer a random number every 100 ms.
type beeper struct {
	on    func(sim.Context)
	quiet *bool // do not ask for rare paths
}

func (b *beeper) Start(ctx sim.Context) { ctx.SetTimer(100*time.Millisecond, "beep") }
func (b *beeper) Timer(ctx sim.Context, _ sim.TimerID, _ string) {
	ctx.Send(1-ctx.ID(), ctx.Rand().Uint64())
	if !*b.quiet && ctx.Buggify("beep: twice") {
		ctx.Send(1-ctx.ID(), uint64(0))
	}
	if b.on != nil {
		b.on(ctx)
	}
	ctx.SetTimer(100*time.Millisecond, "beep")
}
func (b *beeper) Receive(sim.Context, sim.NodeID, sim.Message) {}

const (
	healed = 2 * time.Second
	end    = 3 * time.Second
)

// demo returns a target with two beepers. Every bug does one more thing to it.
func demo(bugs map[string]func(s *sim.Sim, in *Instance, b *beeper)) *Target {
	setup := func(more func(*sim.Sim, *Instance, *beeper)) Setup {
		return func(s *sim.Sim, _ *Gate) (Instance, error) {
			b := &beeper{quiet: new(bool)}
			in := Instance{Faults: fault.Profile{End: healed}, Checks: invariant.New(s)}
			for _, name := range []string{"left", "right"} {
				s.AddNode(name, func(sim.NodeID) sim.Node {
					return &beeper{quiet: b.quiet, on: func(ctx sim.Context) {
						if b.on != nil {
							b.on(ctx)
						}
					}}
				})
			}
			s.At(end, "done", s.Stop)
			if more != nil {
				more(s, &in, b)
			}
			return in, nil
		}
	}
	t := &Target{
		Name: "demo", About: "two nodes that beep",
		Config: func() (sim.Config, error) {
			network, err := net.New(net.Config{Default: net.LAN()})
			return sim.Config{Network: network, MaxTime: time.Minute}, err
		},
		Setup: setup(nil),
	}
	for _, name := range []string{"a", "b"} {
		if more, ok := bugs[name]; ok {
			t.Bugs = append(t.Bugs, Bug{Name: name, About: "bug " + name, Setup: setup(more)})
		}
	}
	return t
}

func withBug(more func(s *sim.Sim, in *Instance, b *beeper)) *Target {
	return demo(map[string]func(*sim.Sim, *Instance, *beeper){"a": more})
}

func execute(t *testing.T, tgt *Target, spec Spec, o Options) Report {
	t.Helper()
	rep, err := Execute(tgt, spec, o)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

// record puts a history into the instance that ends with a read of value.
func record(value string) func(*sim.Sim, *Instance, *beeper) {
	return func(s *sim.Sim, in *Instance, _ *beeper) {
		rec := history.NewRecorder(s.Now)
		in.Recorder, in.Model = rec, lincheck.Register("0")
		in.Counters = func() []Counter { return CountOps(rec) }
		s.At(time.Second, "client", func() {
			w := rec.Invoke(0, history.Call{Do: history.Write, Key: "x", Value: "1"})
			_ = rec.OK(w, history.Reply{})
			f := rec.Invoke(0, history.Call{Do: history.Write, Key: "x", Value: "2"})
			_ = rec.Fail(f, "")
			rec.Invoke(1, history.Call{Do: history.Read, Key: "y"})
		})
		s.At(1500*time.Millisecond, "client", func() {
			r := rec.Invoke(0, history.Call{Do: history.Read, Key: "x"})
			_ = rec.OK(r, history.Reply{Value: value, OK: true})
		})
	}
}

func TestOutcomes(t *testing.T) {
	broken := errors.New("broken")
	tests := []struct {
		name    string
		bug     func(s *sim.Sim, in *Instance, b *beeper)
		o       Options
		outcome Outcome
		oracle  string
		at      time.Duration
		node    sim.NodeID
		text    string // part of the message, or of what is undecided
	}{
		{name: "pass", outcome: Pass},
		{name: "pass with history", bug: record("1"), outcome: Pass},
		{name: "assertion", outcome: Fail, oracle: "assertion", at: 100 * time.Millisecond, node: 0, text: "no beep",
			bug: func(_ *sim.Sim, _ *Instance, b *beeper) { b.on = func(ctx sim.Context) { ctx.Failf("no beep") } }},
		{name: "invariant", outcome: Fail, oracle: "invariant: all is well", at: time.Second, node: -1, text: "broken",
			bug: func(s *sim.Sim, in *Instance, _ *beeper) {
				in.Checks.Always("all is well", func() error {
					if s.Now() >= time.Second {
						return broken
					}
					return nil
				})
				s.At(time.Second, "tick", func() {})
			}},
		{name: "panic", outcome: Fail, oracle: "panic", at: time.Second, node: -1, text: "oops",
			bug: func(s *sim.Sim, _ *Instance, _ *beeper) { s.At(time.Second, "bang", func() { panic("oops") }) }},
		{name: "history", bug: record("2"), outcome: Fail, oracle: OracleLinearizability, at: 1500 * time.Millisecond, node: 0, text: `no order explains #3`},
		{name: "engine before history", outcome: Fail, oracle: "assertion", at: 1700 * time.Millisecond, node: 0, text: "late",
			bug: func(s *sim.Sim, in *Instance, b *beeper) {
				record("2")(s, in, b)
				b.on = func(ctx sim.Context) {
					if ctx.Now() > 1650*time.Millisecond {
						ctx.Failf("late")
					}
				}
			}},
		{name: "cut off", o: Options{MaxEvents: 5}, outcome: Unknown, text: "max-events"},
		{name: "cut off by time", outcome: Unknown, text: "max-time",
			bug: func(s *sim.Sim, _ *Instance, _ *beeper) { s.At(end-1, "slow down", func() { s.RunFor(0) }) }},
		{name: "convicted although cut off", bug: record("2"), o: Options{MaxEvents: 70}, outcome: Fail, oracle: OracleLinearizability, at: 1500 * time.Millisecond, text: "no order"},
		{name: "checker gives up", bug: record("1"), o: Options{MaxSteps: 1}, outcome: Unknown, text: "ran out of steps"},
		{name: "liveness undecided", outcome: Unknown, text: "decided: something happens",
			bug: func(_ *sim.Sim, in *Instance, _ *beeper) {
				in.Checks.Eventually("something happens", healed, time.Hour, func() error { return invariant.ErrNotYet })
			}},
		{name: "no checks", outcome: Pass, bug: func(_ *sim.Sim, in *Instance, _ *beeper) { in.Checks = nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tgt := withBug(tt.bug)
			if tt.name == "cut off by time" {
				tgt = demo(nil)
				config := tgt.Config
				tgt.Config = func() (sim.Config, error) { c, err := config(); c.MaxTime = end - 1; return c, err }
			}
			spec := Spec{Plan: &fault.Plan{}}
			if len(tgt.Bugs) > 0 && tt.bug != nil {
				spec.Bug = "a"
			}
			rep := execute(t, tgt, spec, tt.o)
			if rep.Outcome != tt.outcome {
				t.Fatalf("outcome %s: %v %v", rep.Outcome, rep.Failure, rep.Undecided)
			}
			if (rep.Failure != nil) != (tt.outcome == Fail) || (len(rep.Undecided) > 0) != (tt.outcome == Unknown) {
				t.Fatalf("failure %v, undecided %v", rep.Failure, rep.Undecided)
			}
			if f := rep.Failure; f != nil {
				if f.Oracle != tt.oracle || f.At != tt.at || f.Node != tt.node || !strings.Contains(f.Msg, tt.text) || f.Err == nil {
					t.Errorf("failure %+v", f)
				}
				if !errors.Is(f, f.Err) || !strings.Contains(f.Error(), tt.oracle) {
					t.Errorf("the error is %v", f)
				}
			}
			if tt.outcome == Unknown && !strings.Contains(strings.Join(rep.Undecided, "; "), tt.text) {
				t.Errorf("undecided: %v", rep.Undecided)
			}
			if !reflect.DeepEqual(rep.Nodes, []string{"left", "right"}) {
				t.Errorf("nodes %v", rep.Nodes)
			}
			again := execute(t, tgt, spec, Options{MaxEvents: tt.o.MaxEvents, MaxSteps: tt.o.MaxSteps, CheckDeterminism: true})
			if again.Outcome != rep.Outcome || again.Result.Hash != rep.Result.Hash || again.verdict() != rep.verdict() {
				t.Errorf("the run that was checked for determinism is another: %v", again.verdict())
			}
		})
	}
}

func TestCounters(t *testing.T) {
	rep := execute(t, withBug(record("1")), Spec{Bug: "a", Plan: &fault.Plan{}}, Options{})
	want := []Counter{{"operations answered", 2}, {"operations failed", 1}, {"operations unknown", 1}}
	if !reflect.DeepEqual(rep.Counters, want) || rep.Counter("operations answered") != 2 || rep.Counter("sheep") != 0 {
		t.Errorf("counters %v", rep.Counters)
	}
}

// A plan that is drawn from the seed and the same plan given explicitly are the
// same run.
func TestExplicitPlanIsTheSameRun(t *testing.T) {
	tgt := demo(nil)
	hashes := map[trace.Hash]bool{}
	for seed := range uint64(50) {
		drawn := execute(t, tgt, Spec{Seed: seed}, Options{})
		if drawn.Spec.Plan == nil || drawn.Spec.Plan.Heal != healed {
			t.Fatalf("seed %d: plan %v", seed, drawn.Spec.Plan)
		}
		given := execute(t, tgt, drawn.Spec, Options{})
		if !reflect.DeepEqual(drawn, given) {
			t.Fatalf("seed %d: the runs differ", seed)
		}
		hashes[drawn.Result.Hash] = true
	}
	if len(hashes) != 50 {
		t.Errorf("50 seeds gave %d executions", len(hashes))
	}
}

func TestKinds(t *testing.T) {
	tgt := demo(nil)
	for seed := range uint64(20) {
		rep := execute(t, tgt, Spec{Seed: seed, Kinds: []fault.Kind{fault.Pause}}, Options{})
		for _, f := range rep.Spec.Plan.Faults {
			if f.Name() != string(fault.Pause) {
				t.Fatalf("seed %d: %v", seed, f)
			}
		}
		if again := execute(t, tgt, Spec{Seed: seed, Plan: rep.Spec.Plan, Kinds: []fault.Kind{fault.Crash}}, Options{}); again.Result.Hash != rep.Result.Hash {
			t.Error("Kinds changed an explicit plan")
		}
	}
	// All kinds, in every seed, and not each with probability 1/2.
	quiet := 0
	for seed := range uint64(100) {
		if rep := execute(t, tgt, Spec{Seed: seed, Kinds: []fault.Kind{fault.RarePaths}}, Options{}); rep.Spec.Plan.Buggify == nil {
			quiet++
		}
	}
	if quiet > 0 {
		t.Errorf("%d of 100 plans leave out the kind", quiet)
	}
}

func TestSpecErrors(t *testing.T) {
	pause := []fault.Fault{{At: time.Second, Pause: []sim.NodeID{0}}}
	noNet := demo(nil)
	noNet.Config = func() (sim.Config, error) { return sim.Config{}, nil }
	badConfig := demo(nil)
	badConfig.Config = func() (sim.Config, error) { return sim.Config{}, errors.New("no config") }
	badLimit := demo(nil)
	badLimit.Config = func() (sim.Config, error) { return sim.Config{MaxTime: -1}, nil }
	badSetup := demo(nil)
	badSetup.Setup = func(*sim.Sim, *Gate) (Instance, error) { return Instance{}, errors.New("no setup") }
	badHistory := withBug(func(s *sim.Sim, in *Instance, b *beeper) {
		record("1")(s, in, b)
		in.Model = lincheck.Queue()
	})
	for _, tt := range []struct {
		name string
		tgt  *Target
		spec Spec
		want string
	}{
		{"unknown bug", withBug(nil), Spec{Bug: "z"}, `no bug "z", only a`},
		{"no bugs", demo(nil), Spec{Bug: "z"}, "no planted bugs"},
		{"never heals", demo(nil), Spec{Plan: &fault.Plan{Faults: pause}}, "heals never, but this target expects that by 2s"},
		{"heals late", demo(nil), Spec{Plan: &fault.Plan{Faults: pause, Heal: 3 * time.Second}}, "heals at 3s"},
		{"rare paths never end", demo(nil), Spec{Plan: &fault.Plan{Buggify: &sim.Buggify{}}}, "heals never"},
		{"invalid plan", demo(nil), Spec{Plan: &fault.Plan{Faults: []fault.Fault{{}}, Heal: time.Second}}, "want one"},
		{"unknown kind", demo(nil), Spec{Kinds: []fault.Kind{"flood"}}, `unknown kind "flood"`},
		{"kind without device", noNet, Spec{Kinds: []fault.Kind{fault.Loss}, Seed: 1}, "needs a run with"},
		{"config", badConfig, Spec{}, "no config"},
		{"engine config", badLimit, Spec{}, "MaxTime"},
		{"setup", badSetup, Spec{}, "no setup"},
		{"history", badHistory, Spec{Bug: "a"}, "cannot"},
	} {
		for _, twice := range []bool{false, true} {
			if _, err := Execute(tt.tgt, tt.spec, Options{CheckDeterminism: twice}); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("%s: error %v, want %q", tt.name, err, tt.want)
			}
		}
	}
}

func TestTheCallersPlanIsLeftAlone(t *testing.T) {
	plan := fault.Plan{Heal: healed, Faults: []fault.Fault{{At: 1, For: time.Second, Crash: []sim.NodeID{1}}}}
	kept := plan.Clone()
	rep := execute(t, demo(nil), Spec{Plan: &plan}, Options{})
	rep.Spec.Plan.Faults[0].Crash[0] = 0
	if !reflect.DeepEqual(plan, kept) {
		t.Error("the plan changed")
	}
}

func TestDeterminismCheckFindsLeaks(t *testing.T) {
	runs := 0
	for _, tt := range []struct {
		name, want string
		bug        func(s *sim.Sim, in *Instance, b *beeper)
	}{
		{"execution", "traces diverge", func(_ *sim.Sim, _ *Instance, b *beeper) {
			b.on = func(ctx sim.Context) { ctx.Logf("run %d", runs) }
		}},
		{"history", "histories differ", func(s *sim.Sim, in *Instance, b *beeper) {
			record("1")(s, in, b)
			s.At(1800*time.Millisecond, "extra", func() { in.Recorder.Invoke(runs, history.Call{Do: history.Read}) })
		}},
		{"verdict", "verdicts differ", func(_ *sim.Sim, in *Instance, _ *beeper) {
			if runs%2 == 1 { // the first of two runs
				in.Checks.Eventually("maybe", healed, time.Hour, func() error { return invariant.ErrNotYet })
			} else {
				in.Checks.Eventually("maybe", healed, time.Hour, func() error { return nil })
			}
		}},
		{"plan", "plans differ", func(_ *sim.Sim, in *Instance, b *beeper) {
			*b.quiet = true // or the executions would differ too
			in.Faults.Kinds, in.Faults.Steady = []fault.Kind{fault.RarePaths}, runs%2 == 0
		}},
	} {
		tgt := withBug(func(s *sim.Sim, in *Instance, b *beeper) { runs++; tt.bug(s, in, b) })
		found := false
		for seed := range uint64(30) { // the last one needs a seed that leaves the kind out
			rep := execute(t, tgt, Spec{Seed: seed, Bug: "a"}, Options{CheckDeterminism: true})
			if f := rep.Failure; f != nil {
				if rep.Outcome != Fail || f.Oracle != OracleDeterminism || !strings.Contains(f.Detail, tt.want) || len(rep.Undecided) > 0 {
					t.Errorf("%s: %s %+v", tt.name, rep.Outcome, f)
				}
				found = true
			}
		}
		if !found {
			t.Errorf("%s: not noticed", tt.name)
		}
	}
}

func TestTraceOption(t *testing.T) {
	for _, twice := range []bool{false, true} {
		var rec trace.Recorder
		rep := execute(t, demo(nil), Spec{Seed: 3}, Options{Trace: &rec, CheckDeterminism: twice})
		if len(rec.Events) == 0 {
			t.Fatal("no trace")
		}
		for i, e := range rec.Events {
			if e.Seq != uint64(i)+1 {
				t.Fatalf("event %d has number %d: more than one run was traced", i, e.Seq)
			}
		}
		if last := rec.Events[len(rec.Events)-1]; last.At != rep.Result.Time {
			t.Errorf("the trace ends at %v, the run at %v", last.At, rep.Result.Time)
		}
	}
}

func TestValidate(t *testing.T) {
	if err := withBug(nil).Validate(); err != nil {
		t.Error(err)
	}
	for name, change := range map[string]func(*Target){
		"name":       func(t *Target) { t.Name = "" },
		"about":      func(t *Target) { t.About = "" },
		"config":     func(t *Target) { t.Config = nil },
		"setup":      func(t *Target) { t.Setup = nil },
		"bug":        func(t *Target) { t.Bugs[0].Setup = nil },
		"bug about":  func(t *Target) { t.Bugs[0].About = "" },
		"bug name":   func(t *Target) { t.Bugs[0].Name = "" },
		"same names": func(t *Target) { t.Bugs = append(t.Bugs, t.Bugs[0]) },
	} {
		tgt := withBug(nil)
		change(tgt)
		if tgt.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestReproRoundTrip(t *testing.T) {
	tgt := withBug(record("2"))
	for seed := range uint64(30) {
		seed = 1<<64 - 1 - seed // too large for a float
		rep := execute(t, tgt, Spec{Seed: seed, Bug: "a", Kinds: []fault.Kind{fault.Partition, fault.RarePaths}}, Options{})
		repro := rep.Repro()
		if repro.Spec.Kinds != nil {
			t.Fatal("a repro with an explicit plan has kinds")
		}
		var b bytes.Buffer
		if err := repro.Write(&b); err != nil {
			t.Fatal(err)
		}
		if text := b.String(); !strings.Contains(text, fmt.Sprintf(`"seed": "%d"`, seed)) || strings.Contains(text, `\u003e`) {
			t.Fatalf("file:\n%s", text)
		}
		back, err := ReadRepro(&b)
		if err != nil {
			t.Fatal(err)
		}
		if back.Expect != repro.Expect || back.Target != "demo" || back.Expect.Oracle != OracleLinearizability || back.Expect.Message == "" {
			t.Fatalf("read back %+v", back)
		}
		again := execute(t, tgt, back.Spec, Options{})
		if m := back.Compare(&again); m != MatchExact {
			t.Fatalf("seed %d: match %d", seed, m)
		}
	}
}

func TestCompare(t *testing.T) {
	base := Repro{Expect: Expectation{Outcome: Fail, Oracle: "x", Message: "m", Hash: trace.Hash{}.String()}}
	for _, tt := range []struct {
		rep  Report
		want Match
	}{
		{Report{Outcome: Fail, Failure: &Failure{Oracle: "x", Msg: "other words"}}, MatchExact},
		{Report{Outcome: Fail, Failure: &Failure{Oracle: "x"}, Result: sim.Result{Hash: trace.Hash{1}}}, MatchOutcome},
		{Report{Outcome: Fail, Failure: &Failure{Oracle: "y"}}, MatchNone},
		{Report{Outcome: Pass}, MatchNone},
		{Report{Outcome: Unknown}, MatchNone},
	} {
		if got := base.Compare(&tt.rep); got != tt.want {
			t.Errorf("%+v: match %d, want %d", tt.rep.Failure, got, tt.want)
		}
	}
	pass := Repro{Expect: Expectation{Outcome: Pass, Hash: trace.Hash{}.String()}}
	if pass.Compare(&Report{Outcome: Unknown}) != MatchNone || pass.Compare(&Report{Outcome: Pass}) != MatchExact {
		t.Error("an unknown outcome is not a pass")
	}
}

func TestReadReproErrors(t *testing.T) {
	good := `{"version":1,"target":"demo","seed":"7","expect":{"outcome":"fail","oracle":"x","hash":"00"},"plan":{"faults":[]}}`
	if _, err := ReadRepro(strings.NewReader(good)); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, from, to, want string }{
		{"syntax", `{"version"`, `{version`, "invalid character"},
		{"version", `"version":1`, `"version":2,"new":true`, "version 2, want 1"},
		{"unknown field", `"seed"`, `"sead":1,"seed"`, "unknown field"},
		{"target", `"demo"`, `""`, "names no target"},
		{"no plan", `,"plan":{"faults":[]}`, ``, "no plan"},
		{"bad plan", `"faults":[]`, `"fault":[]`, "unknown field"},
		{"no expectation", `"expect":{"outcome":"fail","oracle":"x","hash":"00"},`, ``, "what to expect"},
		{"outcome", `"fail"`, `"meh"`, `unknown outcome "meh"`},
		{"failure without oracle", `"oracle":"x",`, ``, "with oracle"},
		{"pass with oracle", `"fail"`, `"pass"`, "with oracle"},
		{"seed", `"7"`, `"-7"`, "cannot unmarshal"},
		{"load", `"expect"`, `"load":{"ops":2,"skip":[3]},"expect"`, "operation 3"},
		{"load time", `"expect"`, `"load":{"from":"soon"},"expect"`, "invalid duration"},
		{"load field", `"expect"`, `"load":{"opps":2},"expect"`, "unknown field"},
	} {
		text := strings.Replace(good, tt.from, tt.to, 1)
		if text == good {
			t.Fatalf("%s changes nothing", tt.name)
		}
		if _, err := ReadRepro(strings.NewReader(text)); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: error %v, want %q", tt.name, err, tt.want)
		}
	}
	if err := (&Repro{Target: "demo"}).Write(&bytes.Buffer{}); err == nil {
		t.Error("wrote a repro without a plan")
	}
}
