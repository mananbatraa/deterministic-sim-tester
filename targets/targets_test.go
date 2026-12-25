package targets

import (
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/internal/slow"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// seeds returns how many seeds to try with a target: n, or fewer for those that take 100 times
// as long as the others and have a longer sweep among their own tests.
func seeds(tgt *target.Target, n uint64) uint64 {
	switch {
	case tgt.Name == "httpkv":
		return n / 5
	case tgt.Name == "dcache" && strconv.IntSize == 32:
		// One run takes three minutes and 512 MiB in the interpreter, and a few at once are more than the
		// address space has room for. The tests of the package itself do two there.
		return 0
	case tgt.Name == "dcache" && slow.Guests:
		return 1
	case tgt.Name == "raftkv" && slow.Guests:
		return max(n/50, 1)
	case tgt.Name == "raftkv" || tgt.Name == "dcache":
		return max(n/10, 2)
	}
	return n
}

// parallel lets a test of one target run at the same time as those of the others. A run of dcache has eight
// programs with 64 MiB of memory each. The race detector multiplies that, and with several runs at once the tests
// of this package alone took 9 GiB.
func parallel(t *testing.T, tgt *target.Target) {
	if tgt.Name != "dcache" || !slow.Guests {
		t.Parallel()
	}
}

func TestAll(t *testing.T) {
	var names []string
	for _, tgt := range All() {
		if err := tgt.Validate(); err != nil {
			t.Error(err)
		}
		names = append(names, tgt.Name)
		if got, err := Find(tgt.Name); err != nil || got.Name != tgt.Name {
			t.Errorf("Find(%q) = %v, %v", tgt.Name, got, err)
		}
	}
	if !slices.IsSorted(names) || len(slices.Compact(slices.Clone(names))) != len(names) {
		t.Errorf("names %v are not sorted and unique", names)
	}
	if _, err := Find("nothing"); err == nil || !strings.Contains(err.Error(), strings.Join(names, ", ")) {
		t.Errorf("error %v does not list the targets", err)
	}
}

// Every version of every target is deterministic, and seeds and bugs matter.
func TestEveryVersionIsDeterministic(t *testing.T) {
	for _, tgt := range All() {
		for _, bug := range append([]string{""}, tgt.BugNames()...) {
			t.Run(tgt.Name+"/"+bug, func(t *testing.T) {
				parallel(t, &tgt)
				hashes := map[trace.Hash]bool{}
				n := seeds(&tgt, 10)
				for seed := range n {
					rep, err := target.Execute(&tgt, target.Spec{Seed: seed, Bug: bug}, target.Options{CheckDeterminism: true})
					if err != nil {
						t.Fatal(err)
					}
					if rep.Failure != nil && rep.Failure.Oracle == target.OracleDeterminism {
						t.Fatalf("seed %d: %s", seed, rep.Failure.Detail)
					}
					hashes[rep.Result.Hash] = true
				}
				if len(hashes) != int(n) {
					t.Errorf("%d seeds gave %d executions", n, len(hashes))
				}
			})
		}
	}
}

// The network is hostile and buggify is off, but nothing else goes wrong: every
// correct target passes without faults, too.
func TestWithoutFaults(t *testing.T) {
	for _, tgt := range All() {
		for seed := range seeds(&tgt, 20) {
			rep, err := target.Execute(&tgt, target.Spec{Seed: seed, Plan: &fault.Plan{}}, target.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if rep.Outcome != target.Pass {
				t.Errorf("%s, seed %d: %s: %v %v", tgt.Name, seed, rep.Outcome, rep.Failure, rep.Undecided)
			}
			if len(rep.Counters) == 0 && tgt.Name != "pingpong" {
				t.Errorf("%s counts nothing", tgt.Name)
			}
		}
	}
}

// randomLoad draws limits for a workload of n operations in a run of the given
// length.
func randomLoad(r *rand.Rand, n int, length time.Duration) target.Load {
	load := target.Load{Ops: 1 + r.IntN(n)}
	if r.IntN(2) == 0 {
		load.From = time.Duration(r.Int64N(int64(length)))
	}
	for i := 1; i <= load.Ops; i++ {
		if r.IntN(3) == 0 {
			load.Skip = append(load.Skip, i)
		}
	}
	return load
}

// A part of the workload is no reason to fail for a correct system, or the shrinker
// would find failures that are its own.
func TestCorrectVersionsPassWithAPartOfTheWorkload(t *testing.T) {
	for _, tgt := range All() {
		if !tgt.Limits {
			continue
		}
		t.Run(tgt.Name, func(t *testing.T) {
			parallel(t, &tgt)
			done := 0
			n := seeds(&tgt, 200)
			for seed := range n {
				r := rand.New(rand.NewPCG(seed, 7))
				load := randomLoad(r, 40, 12*time.Second)
				rep, err := target.Execute(&tgt, target.Spec{Seed: seed, Load: load}, target.Options{})
				if err != nil {
					t.Fatal(err)
				}
				if rep.Outcome != target.Pass {
					t.Errorf("seed %d, %v: %s: %v %v", seed, load, rep.Outcome, rep.Failure, rep.Undecided)
				}
				if rep.Ops > load.Ops {
					t.Errorf("seed %d: %d operations, although the limit is %d", seed, rep.Ops, load.Ops)
				}
				drift := slices.ContainsFunc(rep.Spec.Plan.Faults, func(f fault.Fault) bool { return f.Name() == string(fault.ClockDrift) })
				if len(rep.History) > 0 && !drift && rep.History[0].Invoke.At < load.From-10*time.Millisecond {
					t.Errorf("seed %d: the first operation begins at %v, not at %v", seed, rep.History[0].Invoke.At, load.From)
				}
				done += rep.Ops - len(load.Skip)
			}
			if done < 5*int(n) {
				t.Errorf("only %d operations", done)
			}
		})
	}
}

// What comes before the last operation stays the same if there are no more after it,
// and a limit that is not reached changes nothing.
func TestALimitCutsOffTheEnd(t *testing.T) {
	for _, tgt := range All() {
		if !tgt.Limits {
			continue
		}
		t.Run(tgt.Name, func(t *testing.T) {
			parallel(t, &tgt)
			for seed := range seeds(&tgt, 10) {
				var all, some trace.Recorder
				run := func(rec *trace.Recorder, load target.Load) target.Report {
					rep, err := target.Execute(&tgt, target.Spec{Seed: seed, Load: load}, target.Options{Trace: rec})
					if err != nil {
						t.Fatal(err)
					}
					return rep
				}
				full := run(&all, target.Load{})
				if same := run(&trace.Recorder{}, target.Load{Ops: full.Ops}); same.Ops != full.Ops {
					t.Errorf("seed %d: %d operations of %d", seed, same.Ops, full.Ops)
				}
				if full.Ops < 10 {
					t.Fatalf("seed %d: only %d operations", seed, full.Ops)
				}
				half := run(&some, target.Load{Ops: full.Ops / 2})
				if half.Ops != full.Ops/2 {
					t.Errorf("seed %d: %d operations, want %d", seed, half.Ops, full.Ops/2)
				}
				equal := 0
				for equal < len(some.Events) && some.Events[equal] == all.Events[equal] {
					equal++
				}
				if tgt.Name != "wal" && equal < len(all.Events)/5 { // wal schedules everything in the beginning
					t.Errorf("seed %d: only the first %d of %d events are the same", seed, equal, len(all.Events))
				}
				none := run(&trace.Recorder{}, target.Load{Ops: 1, Skip: []int{1}})
				// Nothing can come up after the end of the workload.
				if late := run(&trace.Recorder{}, target.Load{From: time.Hour}); late.Ops > 0 {
					t.Errorf("seed %d: %d operations in spite of From", seed, late.Ops)
				}
				if len(none.History) > 0 || none.Counter("values acknowledged") > 0 {
					t.Errorf("seed %d: something was done", seed)
				}
			}
		})
	}
}
