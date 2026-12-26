// Package bench measures how fast a target runs.
//
// It runs the same seeds several times, with every number of workers that is asked
// for, and reports what they cost. As the work is the same every time, down to the last
// event, differences between the rounds come from the machine alone, and a round that
// did something else is an error: every benchmark is also a check of determinism.
package bench

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

// Options say what to measure.
type Options struct {
	// Spec is the run to repeat. Its Seed is the first seed.
	Spec target.Spec
	// Seeds is how many seeds one round runs.
	Seeds uint64
	// Workers are the numbers of runs at the same time to compare. Empty means
	// [DefaultWorkers].
	Workers []int
	// Rounds is how often each of them is measured. Zero means [DefaultRounds].
	Rounds int
	// Run controls each run. A Trace is not allowed.
	Run target.Options
}

// DefaultRounds is an odd number, so that the median is one of the rounds.
const DefaultRounds = 3

// DefaultWorkers returns one worker and one per core.
func DefaultWorkers() []int {
	if n := runtime.GOMAXPROCS(0); n > 1 {
		return []int{1, n}
	}
	return []int{1}
}

// ErrNotDeterministic is returned if two rounds have not done the same.
var ErrNotDeterministic = errors.New("the same seeds gave different runs")

// Result is a finished benchmark.
type Result struct {
	// Work is what every round did. It does not depend on the machine.
	Work Work `json:"work"`
	// Speeds has an entry for each number of workers, in the order of the options.
	Speeds []Speed `json:"speeds"`
}

// Work is what one round did.
type Work struct {
	// Seeds, Failed and Unknown count the runs, and those that did not pass.
	Seeds   uint64 `json:"seeds"`
	Failed  uint64 `json:"failed"`
	Unknown uint64 `json:"unknown"`
	// Events and Virtual are the sums of all events and of all virtual time.
	Events  uint64        `json:"events"`
	Virtual time.Duration `json:"virtual_ns"`
	// Digest identifies the runs: a hash of their hashes.
	Digest string `json:"digest"`
}

// Speed is what a number of workers achieved. Took and what is computed from it are
// those of the median round.
type Speed struct {
	// Workers is how many runs went on at the same time.
	Workers int `json:"workers"`
	// Took is the time of the median round, Fastest and Slowest are the extremes.
	Took    time.Duration `json:"took_ns"`
	Fastest time.Duration `json:"fastest_ns"`
	Slowest time.Duration `json:"slowest_ns"`
	// SeedsPerSecond and EventsPerSecond are rates in real time.
	SeedsPerSecond  float64 `json:"seeds_per_second"`
	EventsPerSecond float64 `json:"events_per_second"`
	// Compression is how much virtual time passes in one unit of real time.
	Compression float64 `json:"compression"`
	// AllocsPerEvent and BytesPerEvent are what the median round took from the heap.
	AllocsPerEvent float64 `json:"allocs_per_event"`
	BytesPerEvent  float64 `json:"bytes_per_event"`
}

// clock returns the time since some moment. Tests have one of their own.
type clock func() time.Duration

// Run measures. The first seed runs once before that, so that no round has to
// compile programs. If ctx is cancelled, Run returns its error.
func Run(ctx context.Context, t *target.Target, o Options) (Result, error) {
	start := time.Now()
	return run(ctx, t, o, func() time.Duration { return time.Since(start) })
}

func run(ctx context.Context, t *target.Target, o Options, now clock) (Result, error) {
	var res Result
	if o.Rounds == 0 {
		o.Rounds = DefaultRounds
	}
	if len(o.Workers) == 0 {
		o.Workers = DefaultWorkers()
	}
	if o.Rounds < 0 {
		return res, errors.New("bench: the number of rounds cannot be negative")
	}
	if i := slices.IndexFunc(o.Workers, func(n int) bool { return n < 1 }); i >= 0 {
		return res, fmt.Errorf("bench: %d workers cannot do anything", o.Workers[i])
	}
	so := sweep.Options{Spec: o.Spec, Seeds: 1, Workers: 1, Run: o.Run}
	if _, err := sweep.Run(ctx, t, so, nil); err != nil {
		return res, fmt.Errorf("bench: %w", err)
	}
	so.Seeds = o.Seeds

	rounds := make([][]round, len(o.Workers))
	first := true
	// One round of each in turn, so that a machine that gets slower or faster
	// does so for all of them.
	for range o.Rounds {
		for i, n := range o.Workers {
			so.Workers = n
			r, err := measure(ctx, t, so, now)
			if err != nil {
				return res, fmt.Errorf("bench: %w", err)
			}
			if first {
				res.Work, first = r.work, false
			} else if r.work != res.Work {
				return res, fmt.Errorf("bench: %w: %+v, and with %d workers %+v", ErrNotDeterministic, res.Work, n, r.work)
			}
			rounds[i] = append(rounds[i], r)
		}
	}
	for i, n := range o.Workers {
		res.Speeds = append(res.Speeds, speed(n, rounds[i]))
	}
	return res, nil
}

// round is one measurement.
type round struct {
	work          Work
	took          time.Duration
	allocs, bytes uint64
}

func measure(ctx context.Context, t *target.Target, o sweep.Options, now clock) (round, error) {
	digest := sha256.New()
	var before, after runtime.MemStats
	runtime.GC() // the garbage of the round before is not our cost
	runtime.ReadMemStats(&before)
	start := now()
	sum, err := sweep.Run(ctx, t, o, func(r *target.Report) error {
		_, _ = digest.Write(r.Result.Hash[:]) // a hash takes everything
		return nil
	})
	took := now() - start
	runtime.ReadMemStats(&after)
	return round{
		work: Work{
			Seeds: sum.Seeds, Failed: sum.Failed, Unknown: sum.Unknown, Events: sum.Events, Virtual: sum.Virtual,
			Digest: hex.EncodeToString(digest.Sum(nil)[:16]),
		},
		took:   took,
		allocs: after.Mallocs - before.Mallocs,
		bytes:  after.TotalAlloc - before.TotalAlloc,
	}, err
}

// speed sums up the rounds, of which there is at least one.
func speed(workers int, rounds []round) Speed {
	slices.SortStableFunc(rounds, func(a, b round) int { return cmp.Compare(a.took, b.took) })
	median := rounds[(len(rounds)-1)/2]
	w := median.work
	return Speed{
		Workers: workers, Took: median.took, Fastest: rounds[0].took, Slowest: rounds[len(rounds)-1].took,
		SeedsPerSecond:  ratio(float64(w.Seeds), median.took.Seconds()),
		EventsPerSecond: ratio(float64(w.Events), median.took.Seconds()),
		Compression:     ratio(w.Virtual.Seconds(), median.took.Seconds()),
		AllocsPerEvent:  ratio(float64(median.allocs), float64(w.Events)),
		BytesPerEvent:   ratio(float64(median.bytes), float64(w.Events)),
	}
}

// ratio returns a/b, or 0 if there is no answer, because JSON has no infinity.
func ratio(a, b float64) float64 {
	if b <= 0 {
		return 0
	}
	return a / b
}
