package shrink

import (
	"cmp"
	"fmt"
	"math"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

// Size says how much there is to understand about a run. The fields are in
// order of importance: a run with fewer faults is smaller, whatever the rest.
type Size struct {
	// Faults is the number of faults in the plan.
	Faults int
	// RarePaths is the number of Buggify points that are active. If the plan
	// does not list them it is not known, and [Unlisted].
	RarePaths int
	// Ops is the number of operations that were carried out, or zero if the
	// target does not count them.
	Ops int
	// Places is how many nodes and links the faults hit, added up. A fault that
	// is everywhere hits all of them.
	Places int
	// Effects is how many different things the faults do, added up.
	Effects int
	// Strength adds up the delays and clock errors.
	Strength time.Duration
	// Time adds up when things happen and how long they last: the shorter the
	// run up to the failure, the smaller.
	Time time.Duration
}

// Unlisted is the number of rare paths in a plan that leaves them to chance.
const Unlisted = math.MaxInt32

// Compare returns a negative number if s is smaller than u, zero if they are equal
// and a positive number if s is larger.
func (s Size) Compare(u Size) int {
	return cmp.Or(
		cmp.Compare(s.Faults, u.Faults), cmp.Compare(s.RarePaths, u.RarePaths), cmp.Compare(s.Ops, u.Ops),
		cmp.Compare(s.Places, u.Places), cmp.Compare(s.Effects, u.Effects),
		cmp.Compare(s.Strength, u.Strength), cmp.Compare(s.Time, u.Time),
	)
}

// String describes what matters most.
func (s Size) String() string {
	text := "no faults"
	if s.Faults > 0 {
		text = count(s.Faults, "fault") + " in " + count(s.Places, "place")
	}
	switch s.RarePaths {
	case 0:
	case Unlisted:
		text += ", random rare paths"
	default:
		text += ", " + count(s.RarePaths, "rare path")
	}
	if s.Ops > 0 {
		text += ", " + count(s.Ops, "operation")
	}
	return text
}

func count(n int, what string) string {
	if n != 1 {
		what += "s"
	}
	return fmt.Sprintf("%d %s", n, what)
}

// Measure returns the size of a finished run.
func Measure(r *target.Report) Size {
	plan, load := r.Spec.Plan, r.Spec.Load
	size := Size{Faults: len(plan.Faults), Time: model.AddTime(plan.Heal, load.From)}
	if b := plan.Buggify; b != nil {
		if size.RarePaths = len(b.Only); size.RarePaths == 0 {
			size.RarePaths = Unlisted
		}
	}
	size.Ops = r.Ops
	for _, n := range load.Skip {
		if n <= r.Ops {
			size.Ops--
		}
	}
	nodes := len(r.Nodes)
	for i := range plan.Faults {
		f := &plan.Faults[i]
		size.Places += len(placesOf(f, nodes))
		for _, e := range effectsOf(f) {
			size.Effects += e.count
			size.Strength = model.AddTime(size.Strength, e.strength)
		}
		size.Time = model.AddTime(size.Time, model.AddTime(f.At, lasting(f, plan.Heal)))
	}
	return size
}

// lasting returns how long a fault is in force. A plan that never heals has no
// answer for one that ends with it; it counts as an hour.
func lasting(f *fault.Fault, heal time.Duration) time.Duration {
	left := time.Hour
	if heal > 0 {
		left = heal - f.At
	}
	switch {
	case f.Flip != nil:
		return 0
	case f.For == 0:
		return left
	default:
		return min(f.For, left)
	}
}
