package raftkv

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/internal/slow"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// fullVar is an environment variable that, if set to 1, makes the tests do everything even where it takes long.
const fullVar = "DST_FULL"

func reduced() bool { return slow.Guests && os.Getenv(fullVar) != "1" }

func execute(t *testing.T, spec target.Spec) target.Report {
	t.Helper()
	tgt := Target()
	rep, err := target.Execute(&tgt, spec, target.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestCorrectClusterPasses(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program for wasm")
	}
	seeds := uint64(100)
	if reduced() {
		seeds = 4 // each takes many seconds here; another step of CI runs all
	}
	hashes := map[trace.Hash]bool{}
	counts := map[string]int{}
	actions := map[history.Action]int{}
	tgt := Target()
	_, err := sweep.Run(context.Background(), &tgt, sweep.Options{Seeds: seeds}, func(rep *target.Report) error {
		if rep.Outcome != target.Pass {
			t.Errorf("seed %d: %s: %v %v", rep.Spec.Seed, rep.Outcome, rep.Failure, rep.Undecided)
		}
		hashes[rep.Result.Hash] = true
		for _, c := range rep.Counters {
			counts[c.Name] += c.Value
		}
		for _, op := range rep.History {
			if op.Outcome == history.OK {
				actions[op.Call.Do]++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hashes) != int(seeds) {
		t.Errorf("%d seeds gave %d executions", seeds, len(hashes))
	}
	t.Logf("%v %v", counts, actions)
	if counts["entries of unknown origin"] > 0 {
		t.Error("the invariants could not follow every log")
	}
	if reduced() {
		return
	}
	// A test that never reaches the interesting states proves nothing.
	n := int(seeds)
	for name, atLeast := range map[string]int{
		"operations answered": 50 * n, "operations unknown": n, "terms with a leader": 2 * n, "entries committed": 50 * n, "snapshots stored": n, "restarts": n,
	} {
		if counts[name] < atLeast {
			t.Errorf("too quiet: %d %s", counts[name], name)
		}
	}
	for _, do := range []history.Action{history.Read, history.Write, history.CAS, history.Delete} {
		if actions[do] < n {
			t.Errorf("too quiet: %d times %s", actions[do], do)
		}
	}
}

// aside is a plan that cuts off the preferred leader together with one client. That random faults do the same
// for long enough takes thousands of seeds.
func aside() *fault.Plan {
	all := []sim.NodeID{0, 1, 2, 3, 4, 5}
	return &fault.Plan{Heal: healed, Faults: []fault.Fault{{
		At: 1200 * time.Millisecond, For: 1700 * time.Millisecond,
		Net: &net.Fault{Links: net.Split([]sim.NodeID{0, 3}, slices.DeleteFunc(all, func(id sim.NodeID) bool { return id == 0 || id == 3 })), Block: true},
	}}}
}

// Every bug is found by one of the oracles that are made for it. The first seed that finds it depends on the
// version of Go that builds the program, so the test names none.
func TestFindsEveryBug(t *testing.T) {
	if testing.Short() || reduced() {
		t.Skip("many runs of real programs")
	}
	want := map[string][]string{
		"forget-vote":     {oneVote, oneLeader, complete, committed},
		"ack-early":       {onQuorum},
		"any-log":         {complete, committed},
		"uneven-timeouts": {target.OracleLinearizability},
		"stale-reads":     {target.OracleLinearizability},
		"one-session":     {target.OracleLinearizability},
		"found-dir-sync":  {durable},
		"found-log-sync":  {durable, string(sim.FailPanic)},
		"found-zero-tail": {string(sim.FailPanic)},
	}
	for _, bug := range bugs {
		t.Run(bug.Name, func(t *testing.T) {
			tgt := Target()
			spec := target.Spec{Bug: bug.Name}
			if bug.Name == "uneven-timeouts" {
				spec.Plan = aside()
			}
			var found *target.Report
			_, err := sweep.Run(context.Background(), &tgt, sweep.Options{Spec: spec, Seeds: 1000, StopAfter: 1}, func(rep *target.Report) error {
				if rep.Outcome != target.Pass {
					found = rep
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if found == nil {
				t.Fatal("not found with 1000 seeds")
			}
			if found.Failure == nil {
				t.Fatalf("seed %d: %s: %v", found.Spec.Seed, found.Outcome, found.Undecided)
			}
			t.Logf("seed %d: %s: %s", found.Spec.Seed, found.Failure.Oracle, found.Failure.Msg)
			if !slices.ContainsFunc(want[bug.Name], func(o string) bool { return strings.HasSuffix(found.Failure.Oracle, o) }) {
				t.Errorf("found by %q, want one of %q", found.Failure.Oracle, want[bug.Name])
			}
			if again := execute(t, found.Spec); again.Result.Hash != found.Result.Hash || again.Outcome != target.Fail {
				t.Errorf("the replay is another run: %s", again.Outcome)
			}
			spec = found.Spec
			spec.Bug = ""
			if rep := execute(t, spec); rep.Outcome != target.Pass {
				t.Errorf("the correct version: %s: %v %v", rep.Outcome, rep.Failure, rep.Undecided)
			}
		})
	}
}
