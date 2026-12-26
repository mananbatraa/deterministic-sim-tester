package httpkv

import (
	"context"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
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
	var crashes, pauses, answered, unknown, swapped, unjudged int
	hashes := map[trace.Hash]bool{}
	tgt := Target()
	_, err := sweep.Run(context.Background(), &tgt, sweep.Options{Seeds: seeds}, func(rep *target.Report) error {
		if rep.Outcome != target.Pass {
			t.Errorf("seed %d: %s: %v %v", rep.Spec.Seed, rep.Outcome, rep.Failure, rep.Undecided)
		}
		hashes[rep.Result.Hash] = true
		crashes += int(rep.Result.Stats.Crashes)
		pauses += int(rep.Result.Stats.Pauses)
		unjudged += notJudged(rep)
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
	if unjudged > seeds/20 {
		t.Errorf("%d of %d runs give the server no time to recover", unjudged, seeds)
	}
}

func notJudged(rep *target.Report) int {
	for _, c := range rep.Counters {
		if c.Name == "recovery not judged" {
			return c.Value
		}
	}
	return -1
}

// Every process that is killed leaves a slow sync in the queue of the disk. The first nightly sweep found a seed
// in which they were not done at the end of the run, so that a correct server could not answer.
func TestDiskThatIsBusyAfterHealing(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program for wasm")
	}
	for delay, want := range map[time.Duration]int{900 * time.Millisecond: 1, time.Millisecond: 0} {
		plan := &fault.Plan{Heal: healed, Faults: []fault.Fault{
			{At: time.Second, Disk: &disk.Fault{Nodes: []sim.NodeID{0}, Delay: delay}},
		}}
		for i := range 5 {
			at := 2*time.Second + time.Duration(i)*200*time.Millisecond
			plan.Faults = append(plan.Faults, fault.Fault{At: at, For: 10 * time.Millisecond, Kill: []sim.NodeID{0}})
		}
		rep := execute(t, target.Spec{Seed: 1, Plan: plan}, target.Options{})
		if rep.Outcome != target.Pass || notJudged(&rep) != want {
			t.Errorf("delay %v: %s, %v, not judged: %d, want %d", delay, rep.Outcome, rep.Failure, notJudged(&rep), want)
		}
	}
}

// Only a backlog from before the healing is an excuse.
func TestRecovery(t *testing.T) {
	for _, tt := range []struct {
		name                 string
		atHealing, afterward time.Duration // until when the disk is busy
		excused              bool
	}{
		{"idle", 0, 0, false},
		{"done in time", end - service, end - service, false},
		{"too late", end - service + 1, end - service + 1, true},
		{"busy later on", healed, end + time.Second, false},
	} {
		now, busy := healed, time.Hour
		r := recovery{now: func() time.Duration { return now }, busyUntil: func() time.Duration { return busy }}
		count := r.count(func() int { return 7 })
		before := count()
		busy = tt.atHealing // another event of the same moment
		if again := count(); before != 7 || again != 7 {
			t.Errorf("%s: %d and %d at the healing", tt.name, before, again)
		}
		now, busy = end, tt.afterward
		if progress := count() > before; progress != tt.excused || r.counter().Value > 0 != tt.excused {
			t.Errorf("%s: progress %v, counter %v", tt.name, progress, r.counter())
		}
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
