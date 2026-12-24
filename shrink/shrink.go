// Package shrink turns a failing run into a smaller one that fails in the same
// way.
//
// What is found by a sweep has dozens of faults and hundreds of operations, nearly
// all of which have nothing to do with the failure. The shrinker leaves out faults and
// operations, makes the rest shorter, weaker and earlier, and keeps every change
// after which the same oracle still finds a violation. Each attempt is a complete
// deterministic run, so nothing about the result is a guess.
//
// The same oracle does not have to mean the same bug. If a system has two, the shrinker can
// begin with one and end with the other, as all shrinkers can.
package shrink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"sync"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/target"
)

// DefaultMaxRuns is the budget if Options.MaxRuns is zero.
const DefaultMaxRuns = 10_000

// Options control the search.
type Options struct {
	// MaxRuns is how many runs to spend on the search. Zero means
	// DefaultMaxRuns. The few runs that confirm the failure in the beginning and
	// the result in the end are not counted.
	MaxRuns int
	// Workers is how many runs to do at the same time. Zero means one per core.
	// It does not change the result.
	Workers int
	// Seeds allows the search to try the seeds from 0 up to this number, when nothing
	// smaller fails with the seed of the repro. The faults are kept, but the
	// workload and the luck of every packet are drawn afresh, so the result can be
	// much smaller and look less like the run that was given. Zero keeps the seed.
	Seeds int
	// Run controls each run. A Trace is not allowed.
	Run target.Options
	// Progress, if set, is told about every improvement.
	Progress func(runs int, size Size)
}

// Result is what the search has found.
type Result struct {
	// Repro is the smallest run that still fails.
	Repro target.Repro
	// Report is the report of that run.
	Report target.Report
	// Before and After are the sizes of the run given and the run found.
	Before, After Size
	// Runs is how many runs of the budget were used.
	Runs int
	// Minimal reports that the search was completed: no single step makes the run any
	// smaller. In particular, without any one of its faults, rare paths or
	// operations it does not fail like this any more. It is false if the budget
	// ran out or the search was cancelled.
	Minimal bool
}

// ErrDoesNotFail is returned if there is nothing to shrink.
var ErrDoesNotFail = errors.New("the run does not fail as the repro says")

// Run shrinks a repro. If ctx is cancelled it returns the best result so far
// together with the error of ctx.
//
// The result depends only on the repro and on MaxRuns and Seeds, unless ctx is
// cancelled.
func Run(ctx context.Context, t *target.Target, r target.Repro, o Options) (Result, error) {
	switch {
	case o.MaxRuns < 0 || o.Workers < 0 || o.Seeds < 0:
		return Result{}, errors.New("shrink: the numbers of runs, workers and seeds cannot be negative")
	case o.Run.Trace != nil:
		return Result{}, errors.New("shrink: the runs cannot be traced")
	case o.Run.CheckDeterminism || r.Expect.Oracle == target.OracleDeterminism:
		return Result{}, errors.New("shrink: a run that is not deterministic cannot be shrunk")
	case r.Target != t.Name:
		return Result{}, fmt.Errorf("shrink: the repro is for %q and not for %q", r.Target, t.Name)
	case r.Spec.Plan == nil:
		return Result{}, errors.New("shrink: the repro has no explicit plan")
	}
	if o.MaxRuns == 0 {
		o.MaxRuns = DefaultMaxRuns
	}
	if o.Workers == 0 {
		o.Workers = runtime.GOMAXPROCS(0)
	}

	s := &search{ctx: ctx, t: t, o: o, oracle: r.Expect.Oracle, refused: map[string]bool{}}
	base, points, err := s.first(r.Spec)
	if err != nil {
		return Result{}, err
	}
	s.accept(base)
	res := Result{Before: s.size}
	s.minimize(points)
	if s.err != nil {
		return Result{}, s.err
	}

	s.tidy()

	// Trust nothing: the file will say that this run fails with this hash.
	o.Run.CheckDeterminism = true
	res.Report, err = target.Execute(t, s.best.Spec, o.Run)
	if err != nil {
		return Result{}, fmt.Errorf("shrink: confirm the result: %w", err)
	}
	if !s.fails(&res.Report) || res.Report.Result.Hash != s.best.Result.Hash {
		return Result{}, fmt.Errorf("shrink: the smallest run ends differently when it is repeated: %w", detail(&res.Report))
	}
	res.Repro, res.After, res.Runs = res.Report.Repro(), s.size, s.runs
	res.Minimal = !s.exhausted && ctx.Err() == nil
	return res, ctx.Err()
}

func detail(r *target.Report) error {
	if r.Failure != nil {
		return r.Failure
	}
	return fmt.Errorf("outcome %s", r.Outcome)
}

// search is the state of one call of Run.
type search struct {
	ctx    context.Context
	t      *target.Target
	o      Options
	oracle string

	best target.Report // of the smallest failing run
	size Size          // of best

	refused   map[string]bool // runs that are known not to be better
	runs      int
	exhausted bool  // the budget ran out
	err       error // ends the search
}

// first repeats the run that was given, and returns the names of the rare paths
// that were active in it.
func (s *search) first(spec target.Spec) (target.Report, []string, error) {
	run, err := target.New(s.t, spec, s.o.Run)
	if err != nil {
		return target.Report{}, nil, fmt.Errorf("shrink: %w", err)
	}
	rep, err := run.Finish()
	if err != nil {
		return target.Report{}, nil, fmt.Errorf("shrink: %w", err)
	}
	if s.oracle == "" || !s.fails(&rep) {
		return rep, nil, fmt.Errorf("shrink: %w: it wants a failure by %q, and there is %w", ErrDoesNotFail, s.oracle, detail(&rep))
	}
	var points []string
	for _, p := range run.Sim().BuggifyPoints() {
		if p.Active {
			points = append(points, p.Name)
		}
	}
	return rep, points, nil
}

func (s *search) fails(r *target.Report) bool {
	return r.Outcome == target.Fail && r.Failure.Oracle == s.oracle
}

func (s *search) accept(r target.Report) {
	s.best, s.size = r, Measure(&r)
}

// done reports whether the search has to stop early.
func (s *search) done() bool { return s.err != nil || s.exhausted || s.ctx.Err() != nil }

// spec returns a copy of the smallest failing spec, to be changed.
func (s *search) spec() target.Spec {
	spec := s.best.Spec
	plan := spec.Plan.Clone()
	spec.Plan = &plan
	spec.Load.Skip = append([]int(nil), spec.Load.Skip...)
	return spec
}

// key identifies a run. The bug never changes.
func key(spec *target.Spec) (string, error) {
	plan, err := json.Marshal(spec.Plan)
	return string(plan) + fmt.Sprintf("%d %+v", spec.Seed, spec.Load), err
}

type attempt struct {
	report target.Report
	err    error
}

// try runs the candidates and makes the first one the best that fails and is
// smaller than the best so far. It returns its index, or -1.
//
// The candidates run at the same time, but everything that counts is as if they had
// been run one by one up to the first success. So the number of workers changes nothing.
func (s *search) try(cands []target.Spec) int {
	if s.done() {
		return -1
	}
	var fresh []int // candidates that were not tried before
	keys := make([]string, len(cands))
	for i := range cands {
		var err error
		if keys[i], err = key(&cands[i]); err != nil {
			s.err = fmt.Errorf("shrink: %w", err)
			return -1
		}
		if !s.refused[keys[i]] {
			fresh = append(fresh, i)
		}
	}
	cut := false
	if left := s.o.MaxRuns - s.runs; len(fresh) > left {
		fresh, cut = fresh[:left], true
	}

	results := make([]attempt, len(fresh))
	var mu sync.Mutex
	next, limit := 0, len(fresh) // nothing from limit on is of interest
	var wg sync.WaitGroup
	for range min(s.o.Workers, len(fresh)) {
		wg.Go(func() {
			for {
				mu.Lock()
				i := next
				next++
				stop := i >= limit || s.ctx.Err() != nil
				mu.Unlock()
				if stop {
					return
				}
				rep, err := target.Execute(s.t, cands[fresh[i]], s.o.Run)
				good := err == nil && s.fails(&rep) && Measure(&rep).Compare(s.size) < 0
				mu.Lock()
				if good || err != nil {
					results[i] = attempt{rep, err}
					limit = min(limit, i+1)
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if s.ctx.Err() != nil {
		return -1 // some may not have been run
	}

	for i, c := range fresh[:limit] {
		s.runs++
		switch r := results[i]; {
		case r.err != nil:
			s.err = fmt.Errorf("shrink: a smaller run is not possible: %w", r.err)
			return -1
		case r.report.Outcome != "":
			s.accept(r.report)
			if s.o.Progress != nil {
				s.o.Progress(s.runs, s.size)
			}
			return c
		}
		s.refused[keys[c]] = true
	}
	s.exhausted = cut
	return -1
}

// vary tries changed copies of the best spec, one for every value.
func vary[T any](s *search, values []T, change func(spec *target.Spec, v T)) int {
	cands := make([]target.Spec, len(values))
	for i, v := range values {
		cands[i] = s.spec()
		change(&cands[i], v)
	}
	return s.try(cands)
}

// lower makes a number smaller for as long as that works.
func lower(s *search, get func(*target.Spec) (v, lo time.Duration), set func(*target.Spec, time.Duration)) {
	for !s.done() {
		if vary(s, earlier(get(&s.best.Spec)), set) < 0 {
			return
		}
	}
}
