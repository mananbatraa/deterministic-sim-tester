package dcache

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/internal/slow"
	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets/dcache/report"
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
	seeds := uint64(60)
	if reduced() {
		seeds = 2 // each takes many seconds here; another step of CI runs all
	}
	hashes := map[trace.Hash]bool{}
	counts := map[string]int{}
	actions := map[history.Action]int{}
	settledOps := 0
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
			if op.Outcome != history.OK {
				continue
			}
			actions[op.Call.Do]++
			if key, inTrouble := report.Key(op.Call.Key); !inTrouble && report.KindOf(key) == report.Hot {
				settledOps++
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
	t.Logf("%v %v, %d on hot keys after settling", counts, actions, settledOps)
	if reduced() {
		return
	}
	// A test that never reaches the interesting states proves nothing.
	n := int(seeds)
	for name, atLeast := range map[string]int{
		"operations answered": 150 * n, "operations unknown": n, "failovers": n / 10, "shutdowns completed": n / 4, "restarts": n / 2, "keys on all nodes of a shard": 10 * n,
	} {
		if counts[name] < atLeast {
			t.Errorf("too quiet: %d %s", counts[name], name)
		}
	}
	for _, do := range []history.Action{history.Read, history.Write, history.Delete} {
		if actions[do] < n {
			t.Errorf("too quiet: %d times %s", actions[do], do)
		}
	}
	if settledOps < 20*n {
		t.Errorf("too quiet: the history that must be linearizable has %d operations", settledOps)
	}
}

// Every bug is found by one of the oracles that are made for it. The first seed that finds it depends on the
// version of Go that builds the program, so the test names none.
func TestFindsEveryBug(t *testing.T) {
	if testing.Short() || reduced() {
		t.Skip("many runs of real programs")
	}
	want := map[string][]string{
		report.ReadReplicas:  {target.OracleLinearizability, noOldValue, noExpired},
		report.NearCache:     {target.OracleLinearizability, noOldValue, noExpired},
		report.Evicts:        {lastCopy, target.OracleLinearizability},
		report.HastyDetector: {lastCopy, noOldValue, oneCluster, replicas, target.OracleLinearizability},
		report.Published:     {lastCopy, noOldValue, oneCluster, replicas},
		report.Restarts:      {lastCopy, noOldValue, handedOver},
	}
	for _, bug := range bugs {
		t.Run(bug.Name, func(t *testing.T) {
			tgt := Target()
			var found *target.Report
			_, err := sweep.Run(context.Background(), &tgt, sweep.Options{Spec: target.Spec{Bug: bug.Name}, Seeds: 1000, StopAfter: 1}, func(rep *target.Report) error {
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
			spec := found.Spec
			spec.Bug = ""
			if rep := execute(t, spec); rep.Outcome != target.Pass {
				t.Errorf("the correct version: %s: %v %v", rep.Outcome, rep.Failure, rep.Undecided)
			}
		})
	}
}
