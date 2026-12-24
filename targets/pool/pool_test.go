package pool

import (
	"context"
	"strings"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

func execute(t *testing.T, spec target.Spec, o target.Options) target.Report {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a program for wasm")
	}
	tgt := Target()
	rep, err := target.Execute(&tgt, spec, o)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestCorrectPoolPasses(t *testing.T) {
	var crashes, pauses, faults uint64
	hashes := map[trace.Hash]bool{}
	const seeds = 200
	if testing.Short() {
		t.Skip("builds a program for wasm")
	}
	tgt := Target()
	_, err := sweep.Run(context.Background(), &tgt, sweep.Options{Seeds: seeds}, func(rep *target.Report) error {
		if rep.Outcome != target.Pass {
			t.Errorf("seed %d: %s: %v %v", rep.Spec.Seed, rep.Outcome, rep.Failure, rep.Undecided)
		}
		hashes[rep.Result.Hash] = true
		crashes += rep.Result.Stats.Crashes
		pauses += rep.Result.Stats.Pauses
		faults += uint64(len(rep.Spec.Plan.Faults))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hashes) != seeds {
		t.Errorf("%d seeds gave %d executions", seeds, len(hashes))
	}
	// A test that never hits its faults proves nothing.
	if crashes < 50 || pauses < 50 || faults < seeds {
		t.Errorf("too quiet: %d crashes, %d pauses, %d faults", crashes, pauses, faults)
	}
}

// Every bug is found quickly, by the check that is meant for it.
func TestFindsEveryBug(t *testing.T) {
	const lost = "the pool has lost"
	symptoms := map[string][]string{
		"late-count":    {"but the limit is 2", lost},
		"ghost-waiter":  {lost},
		"lost-grant":    {lost},
		"failed-dial":   {lost},
		"quiet-discard": {"gave up although the pool had room"},
	}
	for _, bug := range bugs {
		t.Run(bug.Name, func(t *testing.T) {
			t.Parallel()
			seen := map[string]int{}
			for seed := range uint64(100) {
				rep := execute(t, target.Spec{Seed: seed, Bug: bug.Name}, target.Options{})
				if rep.Outcome == target.Pass {
					continue
				}
				if rep.Outcome != target.Fail || rep.Failure.Oracle != string(sim.FailPanic) {
					t.Fatalf("seed %d: %s: %v %v", seed, rep.Outcome, rep.Failure, rep.Undecided)
				}
				for _, s := range symptoms[bug.Name] {
					if strings.Contains(rep.Failure.Msg, s) {
						seen[s]++
					}
				}
			}
			for _, s := range symptoms[bug.Name] {
				if seen[s] == 0 {
					t.Errorf("no seed of 100 shows %q", s)
				}
			}
			t.Log(seen)
		})
	}
}

func TestReplayWithTheRecordedPlan(t *testing.T) {
	for seed := range uint64(20) {
		a := execute(t, target.Spec{Seed: seed, Bug: "lost-grant"}, target.Options{CheckDeterminism: true})
		b := execute(t, a.Spec, target.Options{})
		if a.Result.Hash != b.Result.Hash || a.Outcome != b.Outcome {
			t.Errorf("seed %d: the replay is another run", seed)
		}
	}
}

func TestAnUnfinishedProgramIsNotAPass(t *testing.T) {
	rep := execute(t, target.Spec{Plan: &fault.Plan{}}, target.Options{MaxEvents: 100})
	if rep.Outcome != target.Unknown {
		t.Errorf("outcome %s", rep.Outcome)
	}
}
