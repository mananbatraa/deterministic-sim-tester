package sim

import (
	"fmt"

	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// NondeterminismError reports that two runs of the same configuration did
// different things.
type NondeterminismError struct {
	// Seed is the seed of both runs.
	Seed uint64
	// A and B are the hashes of the two runs.
	A, B trace.Hash
	// Divergence is the first differing event. It is nil when the traces are
	// equal and only the number of random draws differs.
	Divergence *trace.Divergence
}

// Error implements error.
func (e *NondeterminismError) Error() string {
	msg := fmt.Sprintf("sim: seed %d is not deterministic: hashes %v and %v", e.Seed, e.A, e.B)
	if e.Divergence == nil {
		return msg + "; the traces match but the number of random draws differs"
	}
	return msg + "\n" + e.Divergence.String()
}

// CheckDeterminism runs the same simulation twice and returns the first
// result, plus a *NondeterminismError if the runs differ.
//
// setup adds nodes and workload to a fresh run. It must build new state on
// every call: sharing state between the runs is itself a way to make them
// differ. Both traces are held in memory; cfg.Trace sees the first run only.
func CheckDeterminism(cfg Config, setup func(s *Sim) error) (Result, error) {
	var recs [2]trace.Recorder
	var results [2]Result
	user := cfg.Trace
	for i := range recs {
		rec := &recs[i]
		cfg.Trace = rec
		if i == 0 && user != nil {
			cfg.Trace = trace.SinkFunc(func(e trace.Event) {
				rec.Emit(e)
				user.Emit(e)
			})
		}
		s, err := New(cfg)
		if err != nil {
			return Result{}, err
		}
		if err := setup(s); err != nil {
			return Result{}, fmt.Errorf("sim: setup of run %d: %w", i+1, err)
		}
		results[i] = s.Run()
		s.Close()
	}
	a, b := results[0], results[1]
	if a.Hash != b.Hash {
		return a, &NondeterminismError{
			Seed: cfg.Seed, A: a.Hash, B: b.Hash,
			Divergence: trace.Compare(recs[0].Events, recs[1].Events),
		}
	}
	return a, nil
}
