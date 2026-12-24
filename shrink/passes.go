package shrink

import (
	"cmp"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

// minimize makes the best run smaller until nothing helps any more. Every
// improvement makes the size smaller, and there are only so many sizes, so this ends.
func (s *search) minimize(points []string) {
	s.listRarePaths(points)
	for !s.done() {
		before := s.size
		s.faults()
		s.rarePaths()
		s.load()
		s.places()
		s.effects()
		s.times()
		if s.size == before && !s.reseed() {
			return
		}
	}
}

// listRarePaths replaces the choice of the active rare paths by a list of
// them. That is the same run.
func (s *search) listRarePaths(points []string) {
	b := s.best.Spec.Plan.Buggify
	if b == nil {
		return
	}
	if len(points) == 0 {
		vary(s, []*sim.Buggify{nil}, func(spec *target.Spec, b *sim.Buggify) { spec.Plan.Buggify = b })
		return
	}
	if !slices.Equal(b.Only, points) {
		vary(s, [][]string{points}, func(spec *target.Spec, only []string) {
			spec.Plan.Buggify.Activate, spec.Plan.Buggify.Only = 0, only
		})
	}
}

// faults leaves out faults.
func (s *search) faults() {
	ddmin(s.best.Spec.Plan.Faults, func(cands [][]fault.Fault) int {
		return vary(s, cands, func(spec *target.Spec, faults []fault.Fault) {
			spec.Plan.Faults = faults
		})
	})
}

// rarePaths leaves out rare paths.
func (s *search) rarePaths() {
	b := s.best.Spec.Plan.Buggify
	if b == nil {
		return
	}
	ddmin(b.Only, func(cands [][]string) int {
		return vary(s, cands, func(spec *target.Spec, only []string) {
			if len(only) == 0 {
				spec.Plan.Buggify = nil
				return
			}
			spec.Plan.Buggify.Only = slices.Clone(only)
		})
	})
}

// load leaves out operations.
func (s *search) load() {
	if !s.t.Limits || s.best.Ops == 0 {
		return
	}
	// Those after the failure do no harm to anyone. What came before stays exactly
	// the same.
	for !s.done() && vary(s, fewer(s.best.Ops), func(spec *target.Spec, n int) { limit(spec, n) }) >= 0 {
	}
	s.window()
	s.skip()
}

// limit ends the workload after n operations.
func limit(spec *target.Spec, n int) {
	spec.Load.Ops = n
	spec.Load.Skip = slices.DeleteFunc(spec.Load.Skip, func(i int) bool { return i > n })
}

// window looks for a short stretch of the workload that is enough. It has to begin
// afresh somewhere, so this is a search for a similar failure, and not the same
// failure without its past.
func (s *search) window() {
	const starts = 16
	type window struct {
		from time.Duration
		ops  int
	}
	for !s.done() {
		var cands []window
		seen := map[window]bool{}
		for _, n := range fewer(s.size.Ops) {
			for i := range time.Duration(starts) {
				w := window{twoDigits(s.best.Failure.At / starts * i), n}
				if !seen[w] {
					seen[w] = true
					cands = append(cands, w)
				}
			}
		}
		if vary(s, cands, func(spec *target.Spec, w window) { spec.Load = target.Load{From: w.from, Ops: w.ops} }) < 0 {
			return
		}
	}
}

// skip leaves out single operations.
func (s *search) skip() {
	n := s.best.Ops
	var kept []int
	for i := 1; i <= n; i++ {
		if !slices.Contains(s.best.Spec.Load.Skip, i) {
			kept = append(kept, i)
		}
	}
	ddmin(kept, func(cands [][]int) int {
		return vary(s, cands, func(spec *target.Spec, keep []int) {
			last := 1 // there is no way to write "none" but to skip the only one
			if len(keep) > 0 {
				last = keep[len(keep)-1]
			}
			spec.Load.Ops, spec.Load.Skip = last, nil
			for i := 1; i <= last; i++ {
				if !slices.Contains(keep, i) {
					spec.Load.Skip = append(spec.Load.Skip, i)
				}
			}
		})
	})
}

// reseed tries to do with one fault less, or with fewer operations, with other
// seeds. It reports whether that worked.
func (s *search) reseed() bool {
	if s.o.Seeds == 0 {
		return false
	}
	each := func(changes int, change func(spec *target.Spec, i int)) bool {
		var cands []target.Spec
		for i := range changes {
			for seed := range s.o.Seeds {
				spec := s.spec()
				spec.Seed = uint64(seed)
				change(&spec, i)
				cands = append(cands, spec)
			}
		}
		return s.try(cands) >= 0
	}
	if each(len(s.best.Spec.Plan.Faults), func(spec *target.Spec, i int) {
		spec.Plan.Faults = slices.Delete(spec.Plan.Faults, i, i+1)
	}) {
		return true
	}
	if !s.t.Limits {
		return false
	}
	ops := fewer(s.size.Ops)
	return each(len(ops), func(spec *target.Spec, i int) {
		spec.Load = target.Load{From: spec.Load.From, Ops: ops[i]}
	})
}

// places makes faults hit fewer nodes and links.
func (s *search) places() {
	for i := range s.best.Spec.Plan.Faults {
		at := placesOf(&s.best.Spec.Plan.Faults[i], len(s.best.Nodes))
		if len(at) < 2 {
			continue
		}
		ddmin(at, func(cands [][]place) int {
			// A fault without a place is no fault, and faults has tried without.
			none := 0
			if len(cands[0]) == 0 {
				none = 1
			}
			j := vary(s, cands[none:], func(spec *target.Spec, at []place) { setPlaces(&spec.Plan.Faults[i], at) })
			if j < 0 {
				return -1
			}
			return j + none
		})
	}
}

// effects makes faults do less.
func (s *search) effects() {
	for i := range s.best.Spec.Plan.Faults {
		effects := func(spec *target.Spec) []effect { return effectsOf(&spec.Plan.Faults[i]) }
		// First everything that can go. An effect that has been made as weak as possible
		// may need the help of another.
		for k := 0; len(effects(&s.best.Spec)) > 1 && k < len(effects(&s.best.Spec)); {
			if !s.dropEffect(i, k) {
				k++ // otherwise the next one is number k now
			}
		}
		for k, e := range effects(&s.best.Spec) {
			if e.weaken != nil {
				lower(s,
					func(spec *target.Spec) (v, lo time.Duration) { return effects(spec)[k].strength, 1 },
					func(spec *target.Spec, v time.Duration) { effects(spec)[k].weaken(v) })
			}
		}
	}
}

// dropEffect takes effect k away from fault i. What is left may be no fault at
// all, such as one that spares the packets in flight but cuts nothing.
func (s *search) dropEffect(i, k int) bool {
	spec := s.spec()
	effectsOf(&spec.Plan.Faults[i])[k].clear()
	if spec.Plan.Validate(len(s.best.Nodes)) != nil {
		return false
	}
	return s.try([]target.Spec{spec}) == 0
}

// times makes everything shorter and earlier.
func (s *search) times() {
	s.heal()
	s.shift()
	for i := range s.best.Spec.Plan.Faults {
		f := func(spec *target.Spec) *fault.Fault { return &spec.Plan.Faults[i] }
		if f(&s.best.Spec).Flip == nil {
			lower(s,
				func(spec *target.Spec) (v, lo time.Duration) {
					return lasting(f(spec), spec.Plan.Heal), time.Millisecond
				},
				func(spec *target.Spec, v time.Duration) { f(spec).For = v })
		}
		lower(s,
			func(spec *target.Spec) (v, lo time.Duration) { return f(spec).At, 0 },
			func(spec *target.Spec, v time.Duration) {
				// One that lasts to the end would otherwise become longer.
				f(spec).For = lasting(f(spec), spec.Plan.Heal)
				f(spec).At = v
			})
	}
	lower(s,
		func(spec *target.Spec) (v, lo time.Duration) { return spec.Load.From, 0 },
		func(spec *target.Spec, v time.Duration) { spec.Load.From = v })
	s.heal()
}

// tidy writes the plan of the best run in the way that is easiest to read: in
// the order of time, and without an end for faults that outlast the plan.
func (s *search) tidy() {
	spec := s.spec()
	plan := spec.Plan
	for i := range plan.Faults {
		if f := &plan.Faults[i]; plan.Heal > 0 && f.For >= plan.Heal-f.At {
			f.For = 0
		}
	}
	slices.SortStableFunc(plan.Faults, func(a, b fault.Fault) int { return cmp.Compare(a.At, b.At) })
	// It should be the same run. If it is not, the plan stays as it is.
	rep, err := target.Execute(s.t, spec, s.o.Run)
	if err == nil && s.fails(&rep) && Measure(&rep) == s.size {
		s.accept(rep)
	}
}

// heal lets the plan heal earlier, or not at all if there is nothing to heal.
func (s *search) heal() {
	lower(s,
		func(spec *target.Spec) (v, lo time.Duration) {
			if len(spec.Plan.Faults) == 0 && spec.Plan.Buggify == nil {
				return spec.Plan.Heal, 0
			}
			for _, f := range spec.Plan.Faults {
				lo = max(lo, f.At)
			}
			return spec.Plan.Heal, lo + time.Millisecond
		},
		func(spec *target.Spec, v time.Duration) { spec.Plan.Heal = v })
}

// shift moves everything together, so that the distances stay.
func (s *search) shift() {
	first := func(spec *target.Spec) (time.Duration, bool) {
		var at []time.Duration
		for _, f := range spec.Plan.Faults {
			at = append(at, f.At)
		}
		if spec.Load.From > 0 {
			at = append(at, spec.Load.From)
		}
		if len(at) == 0 {
			return 0, false
		}
		return slices.Min(at), true
	}
	lower(s,
		func(spec *target.Spec) (v, lo time.Duration) {
			v, _ = first(spec)
			return v, 0
		},
		func(spec *target.Spec, v time.Duration) {
			from, ok := first(spec)
			if !ok {
				return
			}
			by := from - v
			for i := range spec.Plan.Faults {
				spec.Plan.Faults[i].At -= by
			}
			if spec.Load.From > 0 {
				spec.Load.From -= by
			}
			if spec.Plan.Heal > 0 {
				spec.Plan.Heal -= by
			}
		})
}
