package httpkv

import (
	"context"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

func execute(t *testing.T, spec target.Spec, o target.Options) target.Report {
	t.Helper()
	tgt := Target()
	rep, err := target.Execute(&tgt, spec, o)
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestCorrectServerPasses(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program for wasm")
	}
	const seeds = 150
	var crashes, pauses, answered, unknown, swapped int
	hashes := map[trace.Hash]bool{}
	tgt := Target()
	_, err := sweep.Run(context.Background(), &tgt, sweep.Options{Seeds: seeds}, func(rep *target.Report) error {
		if rep.Outcome != target.Pass {
			t.Errorf("seed %d: %s: %v %v", rep.Spec.Seed, rep.Outcome, rep.Failure, rep.Undecided)
		}
		hashes[rep.Result.Hash] = true
		crashes += int(rep.Result.Stats.Crashes)
		pauses += int(rep.Result.Stats.Pauses)
		for _, op := range rep.History {
			switch {
			case op.Outcome != history.OK:
				unknown++
			case op.Call.Do == history.CAS && op.Reply.OK:
				swapped++
				fallthrough
			default:
				answered++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(hashes) != seeds {
		t.Errorf("%d seeds gave %d executions", seeds, len(hashes))
	}
	t.Logf("%d crashes, %d pauses, %d operations answered, %d without an answer, %d swaps", crashes, pauses, answered, unknown, swapped)
	// A test that never hits its faults proves nothing, and neither does one that is
	// answered nothing.
	if crashes < seeds || pauses < seeds/2 || answered < 40*seeds || unknown < seeds || swapped < seeds {
		t.Error("too quiet")
	}
}

// Every bug is found by the history alone. The first seed that finds it depends on the version of
// Go that builds the program, so the test names none.
func TestFindsEveryBug(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program for wasm")
	}
	for _, bug := range bugs {
		t.Run(bug.Name, func(t *testing.T) {
			tgt := Target()
			var found *target.Report
			_, err := sweep.Run(context.Background(), &tgt, sweep.Options{
				Spec: target.Spec{Bug: bug.Name}, Seeds: 1000, StopAfter: 1,
			}, func(rep *target.Report) error {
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
			if found.Failure == nil || found.Failure.Oracle != target.OracleLinearizability {
				t.Fatalf("seed %d: %s: %v %v", found.Spec.Seed, found.Outcome, found.Failure, found.Undecided)
			}
			t.Logf("seed %d: %s", found.Spec.Seed, found.Failure.Msg)

			// The plan in the report gives the same run again, and the correct server
			// survives it.
			if again := execute(t, found.Spec, target.Options{}); again.Result.Hash != found.Result.Hash || again.Outcome != target.Fail {
				t.Errorf("the replay is another run: %s", again.Outcome)
			}
			spec := found.Spec
			spec.Bug = ""
			if rep := execute(t, spec, target.Options{}); rep.Outcome != target.Pass {
				t.Errorf("the correct server: %s: %v %v", rep.Outcome, rep.Failure, rep.Undecided)
			}
		})
	}
}
