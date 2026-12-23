// Package sweep runs a target with many seeds, on all cores.
//
// Every seed is a simulation of its own that shares nothing with the others, so
// this is the one place where parallelism is harmless. Reports are delivered in
// the order of the seeds and the summary depends only on them: how many workers
// there are, and how fast they are, changes nothing but the time it takes.
package sweep

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/target"
)

// Options say what to run.
type Options struct {
	// Spec is the run to repeat. Its Seed is the first seed.
	Spec target.Spec
	// Seeds is how many seeds to run.
	Seeds uint64
	// Workers is how many run at the same time. Zero means one per core.
	Workers int
	// StopAfter ends the sweep after that many failures. Zero means never.
	StopAfter int
	// Run controls each run. A Trace would receive the events of all runs at
	// once, so it is not allowed.
	Run target.Options
}

func (o *Options) validate() error {
	var errs []error
	if o.Seeds == 0 {
		errs = append(errs, errors.New("there are no seeds to run"))
	} else if o.Spec.Seed > math.MaxUint64-(o.Seeds-1) {
		errs = append(errs, fmt.Errorf("%d seeds from %d on is more than there are", o.Seeds, o.Spec.Seed))
	}
	if o.Workers < 0 || o.StopAfter < 0 {
		errs = append(errs, errors.New("the number of workers and of failures to stop after cannot be negative"))
	}
	if o.Run.Trace != nil {
		errs = append(errs, errors.New("a sweep cannot be traced"))
	}
	return errors.Join(errs...)
}

// Summary adds up the reports of a sweep.
type Summary struct {
	// Seeds counts the reports. It is less than what was asked for if the sweep
	// was stopped.
	Seeds uint64
	// Passed, Failed and Unknown count the outcomes.
	Passed, Failed, Unknown uint64
	// Oracles says which oracles failed how often, the most frequent first.
	Oracles []OracleCount
	// Events and Virtual are the sums of all events and of all virtual time.
	Events  uint64
	Virtual time.Duration
}

// OracleCount counts the failures of one oracle.
type OracleCount struct {
	// Oracle is its name.
	Oracle string
	// Count is how many seeds failed.
	Count uint64
	// First is the first seed that did.
	First uint64
}

func (s *Summary) add(r *target.Report) {
	s.Seeds++
	s.Events += r.Result.Events
	s.Virtual += r.Result.Time
	switch r.Outcome {
	case target.Pass:
		s.Passed++
	case target.Fail:
		s.Failed++
		i := slices.IndexFunc(s.Oracles, func(c OracleCount) bool { return c.Oracle == r.Failure.Oracle })
		if i < 0 {
			i = len(s.Oracles)
			s.Oracles = append(s.Oracles, OracleCount{Oracle: r.Failure.Oracle, First: r.Spec.Seed})
		}
		s.Oracles[i].Count++
	default:
		s.Unknown++
	}
}

type result struct {
	report target.Report
	err    error
}

type job struct {
	seed uint64
	out  chan<- result // has room for the result
}

// Run runs all seeds and calls each, if it is not nil, with every report in the
// order of the seeds, from the goroutine of the caller. An error of a run or of
// each ends the sweep. If ctx is cancelled, Run returns its error. The summary
// covers the reports up to then in any case.
func Run(ctx context.Context, t *target.Target, o Options, each func(*target.Report) error) (Summary, error) {
	var sum Summary
	if err := o.validate(); err != nil {
		return sum, fmt.Errorf("sweep: %w", err)
	}
	workers := o.Workers
	if workers == 0 {
		workers = runtime.GOMAXPROCS(0)
	}
	if o.Seeds < uint64(workers) {
		workers = int(o.Seeds)
	}

	ctx, cancel := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait() // runs after cancel
	defer cancel()

	// ordered holds the places of the results in the order of the seeds. Its
	// size bounds how far the workers get ahead of a slow seed.
	ordered := make(chan (<-chan result), 4*workers)
	jobs := make(chan job)
	wg.Go(func() {
		defer close(ordered)
		defer close(jobs)
		for i := range o.Seeds {
			out := make(chan result, 1)
			select {
			case ordered <- out:
			case <-ctx.Done():
				return
			}
			select {
			case jobs <- job{o.Spec.Seed + i, out}:
			case <-ctx.Done():
				out <- result{err: ctx.Err()}
				return
			}
		}
	})
	for range workers {
		wg.Go(func() {
			for j := range jobs {
				spec := o.Spec
				spec.Seed = j.seed
				rep, err := target.Execute(t, spec, o.Run)
				j.out <- result{rep, err}
			}
		})
	}

	for out := range ordered {
		r := <-out
		if r.err != nil {
			return sum, r.err
		}
		sum.add(&r.report)
		slices.SortStableFunc(sum.Oracles, func(a, b OracleCount) int {
			return cmp.Or(cmp.Compare(b.Count, a.Count), cmp.Compare(a.Oracle, b.Oracle))
		})
		if each != nil {
			if err := each(&r.report); err != nil {
				return sum, err
			}
		}
		if o.StopAfter > 0 && sum.Failed >= uint64(o.StopAfter) {
			return sum, nil
		}
	}
	return sum, ctx.Err()
}
