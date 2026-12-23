package register

import (
	"reflect"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

func run(t *testing.T, seed uint64, bug Bug) (target.Report, *sim.Sim) {
	t.Helper()
	spec := target.Spec{Seed: seed}
	if bug != None {
		spec.Bug = bug.String()
	}
	tgt := Target()
	r, err := target.New(&tgt, spec, target.Options{})
	if err != nil {
		t.Fatal(err)
	}
	rep, err := r.Finish()
	if err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	return rep, r.Sim()
}

func TestCorrectServerIsLinearizable(t *testing.T) {
	var ops, unknown, late int
	var crashes, forgot uint64
	for seed := range uint64(300) {
		rep, s := run(t, seed, None)
		if rep.Outcome != target.Pass || rep.Result.Reason != sim.StopRequested {
			t.Fatalf("seed %d: %s: %v %v", seed, rep.Outcome, rep.Failure, rep.Undecided)
		}
		h := rep.History
		if n := rep.Counter("operations answered") + rep.Counter("operations unknown"); n != len(h) {
			t.Fatalf("seed %d: %d of %d operations counted: %v", seed, n, len(h), rep.Counters)
		}
		ops += len(h)
		for i := range h {
			if h[i].Outcome == history.Info {
				unknown++
			}
			if h[i].Outcome == history.OK && h[i].Invoke.At > healed {
				late++
			}
			if h[i].Pending() {
				t.Fatalf("seed %d: still waiting: %v", seed, &h[i])
			}
		}
		crashes += s.Stats().Crashes
		for _, p := range s.BuggifyPoints() {
			forgot += p.Fired
		}
	}
	t.Logf("%d operations, %d with an unknown outcome, %d answered after healing", ops, unknown, late)
	// A test that never hits its faults proves nothing.
	if unknown < 500 || crashes < 100 || forgot < 100 || late < 300*30 {
		t.Errorf("too quiet: %d unknown, %d crashes, %d answers forgotten, %d late answers", unknown, crashes, forgot, late)
	}
}

func TestFindsEveryBug(t *testing.T) {
	const seeds = 300
	for _, bug := range Bugs() {
		t.Run(bug.String(), func(t *testing.T) {
			t.Parallel()
			found := 0
			for seed := range uint64(seeds) {
				rep, _ := run(t, seed, bug)
				switch {
				case rep.Outcome == target.Pass:
					continue
				case rep.Outcome == target.Unknown || rep.Failure.Oracle != target.OracleLinearizability:
					t.Fatalf("seed %d: %s: %v %v", seed, rep.Outcome, rep.Failure, rep.Undecided)
				}
				if found++; found == 1 {
					t.Logf("seed %d: %s", seed, rep.Failure.Detail)
				}
			}
			t.Logf("%d of %d seeds find it", found, seeds)
			if found == 0 {
				t.Error("no seed finds the bug")
			}
		})
	}
}

// The same seed gives the same execution, the same history and the same verdict
// with the same evidence.
func TestRunsAreDeterministic(t *testing.T) {
	hashes := map[trace.Hash]bool{}
	tgt := Target()
	for seed := range uint64(30) {
		spec := target.Spec{Seed: seed, Bug: NoDedup.String()}
		rep, err := target.Execute(&tgt, spec, target.Options{CheckDeterminism: true})
		if err != nil {
			t.Fatal(err)
		}
		if rep.Failure != nil && rep.Failure.Oracle == target.OracleDeterminism {
			t.Fatal(rep.Failure.Detail)
		}
		hashes[rep.Result.Hash] = true
		again, _ := run(t, seed, NoDedup)
		if !reflect.DeepEqual(rep, again) {
			t.Fatalf("seed %d: two runs differ", seed)
		}
	}
	if len(hashes) != 30 {
		t.Errorf("30 seeds gave %d executions", len(hashes))
	}
}

func TestMisuseFailsTheRun(t *testing.T) {
	load := Workload{Keys: []string{"x"}, Think: time.Millisecond, Retry: time.Second, Timeout: time.Second, Until: time.Second}
	for name, do := range map[string]func(s *sim.Sim){
		"garbage to the server": func(s *sim.Sim) {
			s.Invoke(0, 0, "garbage", func(ctx sim.Context, _ sim.Node) { ctx.Send(0, "garbage") })
		},
		"garbage to the client": func(s *sim.Sim) {
			s.Invoke(0, 1, "garbage", func(ctx sim.Context, _ sim.Node) { ctx.Send(1, "garbage") })
		},
		"unknown action": func(s *sim.Sim) {
			s.Invoke(0, 0, "dequeue", func(ctx sim.Context, _ sim.Node) {
				ctx.Send(0, Request{Seq: 1, Call: history.Call{Do: history.Dequeue}})
			})
		},
		"client restart": func(s *sim.Sim) {
			s.At(time.Millisecond, "crash", func() { s.Crash(1); s.Restart(1) })
		},
	} {
		s, err := sim.New(sim.Config{})
		if err != nil {
			t.Fatal(err)
		}
		rec := history.NewRecorder(s.Now)
		s.AddNode("server", func(sim.NodeID) sim.Node { return NewServer(None) })
		s.AddNode("client", func(sim.NodeID) sim.Node { return NewClient(None, 0, load, rec) })
		do(s)
		if res := s.Run(); res.Failure == nil || res.Failure.Kind != sim.FailAssertion {
			t.Errorf("%s: failure = %v", name, res.Failure)
		}
	}
}

func TestBugNames(t *testing.T) {
	seen := map[string]bool{None.String(): true}
	for _, b := range Bugs() {
		if seen[b.String()] || b.String() == "unknown" {
			t.Errorf("bug %d is called %q", b, b)
		}
		seen[b.String()] = true
	}
	if Bug(99).String() != "unknown" {
		t.Error("unknown bug has a name")
	}
}
