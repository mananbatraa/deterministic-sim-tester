// Package target is the common shape of every system that can be tested: what
// a run consists of, how it is judged, and how a failure is written down so that
// it can be replayed.
//
// A [Target] builds the nodes, the workload and the checks of a run. [New]
// combines it with a [Spec], which says which seed, which planted bug and which
// faults, and [Run.Finish] runs it and returns a [Report]. All oracles report
// through the same [Failure], whose Oracle is a stable name, so that a tool can
// ask whether two runs fail in the same way.
package target

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/lincheck"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// Target is a system under test together with its workload and its checks.
type Target struct {
	// Name identifies the target on the command line and in files.
	Name string
	// About describes it in one line.
	About string
	// Config returns the network, clocks, disks and limits of a run. The seed
	// and the trace are filled in later.
	Config func() (sim.Config, error)
	// Setup builds the correct version.
	Setup Setup
	// Bugs are versions with a planted mistake.
	Bugs []Bug
	// Limits says that the workload of every version asks its [Gate], so that a
	// [Load] has an effect.
	Limits bool
}

// Setup adds the nodes, the workload and the checks to a fresh run. It must
// build new state on every call. The workload asks the gate before every operation
// if the target says that it does; see [Target.Limits].
type Setup func(s *sim.Sim, gate *Gate) (Instance, error)

// Bug is a version of a target with a planted mistake.
type Bug struct {
	// Name identifies the bug.
	Name string
	// About says in one line what is wrong.
	About string
	// Setup builds this version.
	Setup Setup
}

// Instance is what a [Setup] tells about the run it has built.
type Instance struct {
	// Faults is what may go wrong. Its End is when everything must have healed;
	// an explicit plan has to respect it too, because the liveness checks count
	// on it.
	Faults fault.Profile
	// Checks are the invariants of the run, if there are any. A liveness check
	// that is still undecided at the end makes the outcome unknown.
	Checks *invariant.Checks
	// Recorder and Model make the run end with a linearizability check of the
	// recorded history. Without a Recorder there is none.
	Recorder *history.Recorder
	Model    lincheck.Model
	// Counters, if set, says after the run how much happened in it. A test that
	// never reaches the interesting states proves nothing.
	Counters func() []Counter
}

// Counter is a number that describes a run.
type Counter struct {
	// Name says what was counted.
	Name string
	// Value is the count.
	Value int
}

// CountOps counts the operations of a history by their outcome.
func CountOps(rec *history.Recorder) []Counter {
	var answered, failed, unknown int
	for _, op := range rec.History() {
		switch op.Outcome {
		case history.OK:
			answered++
		case history.Fail:
			failed++
		default:
			unknown++
		}
	}
	return []Counter{{"operations answered", answered}, {"operations failed", failed}, {"operations unknown", unknown}}
}

// Spec selects one run of a target. The same Spec gives the same execution.
type Spec struct {
	// Bug is the name of the planted bug, or empty for the correct version.
	Bug string
	// Seed determines every random choice.
	Seed uint64
	// Plan is what goes wrong. Nil draws a plan from the seed. The plan that was
	// drawn is in the report, and gives the same execution.
	Plan *fault.Plan
	// Kinds, if not empty, makes a plan that is drawn use all of these kinds of
	// fault and no others. It has no effect on an explicit Plan.
	Kinds []fault.Kind
	// Load limits the workload. Not every target allows that.
	Load Load
}

// setup returns the version of the target that has the given bug.
func (t *Target) setup(bug string) (Setup, error) {
	if bug == "" {
		return t.Setup, nil
	}
	i := slices.IndexFunc(t.Bugs, func(b Bug) bool { return b.Name == bug })
	if i < 0 {
		if len(t.Bugs) == 0 {
			return nil, fmt.Errorf("target: %s has no planted bugs, so no %q", t.Name, bug)
		}
		return nil, fmt.Errorf("target: %s has no bug %q, only %s", t.Name, bug, strings.Join(t.BugNames(), ", "))
	}
	return t.Bugs[i].Setup, nil
}

// BugNames returns the names of the planted bugs.
func (t *Target) BugNames() []string {
	names := make([]string, len(t.Bugs))
	for i, b := range t.Bugs {
		names[i] = b.Name
	}
	return names
}

// Validate checks that the target is complete and that its names are unique.
func (t *Target) Validate() error {
	var errs []error
	if t.Name == "" || t.About == "" {
		errs = append(errs, errors.New("it needs a Name and an About"))
	}
	if t.Config == nil || t.Setup == nil {
		errs = append(errs, errors.New("it needs a Config and a Setup"))
	}
	for i, b := range t.Bugs {
		if b.Name == "" || b.About == "" || b.Setup == nil {
			errs = append(errs, fmt.Errorf("bug %d (%q) is incomplete", i, b.Name))
		}
		if slices.Contains(t.BugNames()[:i], b.Name) {
			errs = append(errs, fmt.Errorf("two bugs are called %q", b.Name))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("target: %q: %w", t.Name, err)
	}
	return nil
}

// checkPlan refuses an explicit plan whose faults outlast those that the target
// is made for. Its liveness checks would blame a correct system.
func checkPlan(p *fault.Plan, end time.Duration) error {
	if len(p.Faults) == 0 && p.Buggify == nil {
		return nil
	}
	if p.Heal == 0 || p.Heal > end {
		healing := "never"
		if p.Heal > 0 {
			healing = "at " + p.Heal.String()
		}
		return fmt.Errorf("target: the plan heals %s, but this target expects that by %v", healing, end)
	}
	return nil
}
