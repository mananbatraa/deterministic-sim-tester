// Package model holds the arithmetic that the simulated devices share: the
// distribution of latencies, how long a transfer takes, and how to turn random
// bits into decisions.
//
// Everything here gives the same result on every platform and never overflows:
// times saturate at the largest duration.
package model

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// Latency describes how long something takes: Base, plus a uniformly random
// part of Jitter, plus, for a TailChance fraction of cases, an exponential
// delay with mean TailMean.
type Latency struct {
	// Base is the minimum.
	Base time.Duration
	// Jitter is the width of the uniform part.
	Jitter time.Duration
	// TailChance is the probability of a slow case.
	TailChance float64
	// TailMean is the mean extra delay of a slow case.
	TailMean time.Duration
	// TailMax caps the extra delay of a slow case. Zero means no cap.
	TailMax time.Duration
}

// Validate checks the fields of l.
func (l Latency) Validate() error {
	return errors.Join(
		NotNegative("Latency.Base", l.Base),
		NotNegative("Latency.Jitter", l.Jitter),
		Probability("Latency.TailChance", l.TailChance),
		NotNegative("Latency.TailMean", l.TailMean),
		NotNegative("Latency.TailMax", l.TailMax),
	)
}

// LatencyDice is how many random values Sample needs.
const LatencyDice = 3

// Sample turns LatencyDice random values into a duration.
func (l *Latency) Sample(dice []uint64) time.Duration {
	d := AddTime(l.Base, Uniform(dice[0], l.Jitter))
	if Chance(dice[1], l.TailChance) {
		d = AddTime(d, rng.Exp(dice[2], l.TailMean, l.TailMax))
	}
	return d
}

// Chance maps random bits to true with probability p.
func Chance(v uint64, p float64) bool { return float64(v>>11)/(1<<53) < p }

// Uniform maps random bits to a duration in [0, d].
func Uniform(v uint64, d time.Duration) time.Duration {
	hi, _ := bits.Mul64(v, uint64(d)+1)
	return time.Duration(hi)
}

// Either returns the probability that at least one of two independent events
// happens.
func Either(p, q float64) float64 {
	if p == 0 || q == 0 {
		return p + q // exact, where the formula would round
	}
	// The conversion forbids fused multiply-add, which rounds differently on
	// the platforms that have it.
	return 1 - float64((1-p)*(1-q))
}

// AddTime adds two durations, saturating at both ends.
func AddTime(a, b time.Duration) time.Duration {
	switch {
	case b > 0 && a > math.MaxInt64-b:
		return math.MaxInt64
	case b < 0 && a < math.MinInt64-b:
		return math.MinInt64
	}
	return a + b
}

// Transmission returns how long size bytes take at a bandwidth in bytes per
// second, rounded up. The bandwidth must be positive.
func Transmission(size uint64, bandwidth int64) time.Duration {
	hi, lo := bits.Mul64(size, uint64(time.Second))
	bw := uint64(bandwidth)
	if hi >= bw {
		return math.MaxInt64
	}
	q, rem := bits.Div64(hi, lo, bw)
	if rem > 0 {
		q++
	}
	if q > math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(q)
}

// Probability returns an error unless p is between 0 and 1.
func Probability(name string, p float64) error {
	if math.IsNaN(p) || p < 0 || p > 1 {
		return fmt.Errorf("%s is %v, want a probability between 0 and 1", name, p)
	}
	return nil
}

// NotNegative returns an error if v is negative.
func NotNegative[T ~int64](name string, v T) error {
	if v < 0 {
		return fmt.Errorf("%s is negative: %v", name, v)
	}
	return nil
}
