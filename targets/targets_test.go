package targets

import (
	"slices"
	"strings"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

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
				t.Parallel()
				hashes := map[trace.Hash]bool{}
				for seed := range uint64(10) {
					rep, err := target.Execute(&tgt, target.Spec{Seed: seed, Bug: bug}, target.Options{CheckDeterminism: true})
					if err != nil {
						t.Fatal(err)
					}
					if rep.Failure != nil && rep.Failure.Oracle == target.OracleDeterminism {
						t.Fatalf("seed %d: %s", seed, rep.Failure.Detail)
					}
					hashes[rep.Result.Hash] = true
				}
				if len(hashes) != 10 {
					t.Errorf("10 seeds gave %d executions", len(hashes))
				}
			})
		}
	}
}

// The network is hostile and buggify is off, but nothing else goes wrong: every
// correct target passes without faults, too.
func TestWithoutFaults(t *testing.T) {
	for _, tgt := range All() {
		for seed := range uint64(20) {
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
