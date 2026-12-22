// Package rng is the only source of randomness in a simulation.
//
// A run starts from one 64-bit seed. Each subsystem (network, disk, workload,
// faults, ...) draws from its own stream, forked from the parent by name, so
// that adding draws to one subsystem never shifts the values another
// subsystem sees. That keeps seeds stable as the simulator grows and makes
// shrinking effective: removing a fault does not reshuffle the workload.
//
// The generator is xoshiro256**, seeded through SplitMix64. It is not
// cryptographically secure and does not need to be.
package rng

import (
	"math"
	"math/bits"
	"time"
)

// Rand is a deterministic pseudo-random stream. It is not safe for concurrent
// use; the simulator is single threaded.
type Rand struct {
	s     [4]uint64
	seed  uint64
	draws uint64
}

// New returns a stream seeded from seed.
func New(seed uint64) *Rand {
	r := &Rand{seed: seed}
	sm := seed
	for i := range r.s {
		r.s[i] = splitmix64(&sm)
	}
	// xoshiro must not start from the all-zero state; splitmix64 never
	// produces four zeros in a row, but be explicit about the invariant.
	if r.s == [4]uint64{} {
		r.s[0] = 1
	}
	return r
}

// Seed returns the seed this stream was created from.
func (r *Rand) Seed() uint64 { return r.seed }

// Draws returns how many 64-bit values the stream has produced. It is part
// of the determinism checks: two replays of a seed must draw the same number
// of values from every stream.
func (r *Rand) Draws() uint64 { return r.draws }

// Fork returns an independent child stream identified by name. Forking the
// same parent seed with the same name always yields the same child, no matter
// how many values the parent has already produced.
func (r *Rand) Fork(name string) *Rand {
	return New(mix(r.seed, fnv1a(name)))
}

// Uint64 returns a uniformly distributed 64-bit value.
func (r *Rand) Uint64() uint64 {
	r.draws++
	s := &r.s
	result := bits.RotateLeft64(s[1]*5, 7) * 9
	t := s[1] << 17
	s[2] ^= s[0]
	s[3] ^= s[1]
	s[1] ^= s[2]
	s[0] ^= s[3]
	s[2] ^= t
	s[3] = bits.RotateLeft64(s[3], 45)
	return result
}

// Uint64n returns a uniform value in [0, n). It panics if n == 0. It uses
// Lemire's multiply-and-reject method, so there is no modulo bias.
func (r *Rand) Uint64n(n uint64) uint64 {
	if n == 0 {
		panic("rng: Uint64n(0)")
	}
	hi, lo := bits.Mul64(r.Uint64(), n)
	if lo < n {
		thresh := -n % n
		for lo < thresh {
			hi, lo = bits.Mul64(r.Uint64(), n)
		}
	}
	return hi
}

// Intn returns a uniform int in [0, n). It panics if n <= 0.
func (r *Rand) Intn(n int) int {
	if n <= 0 {
		panic("rng: Intn with n <= 0")
	}
	return int(r.Uint64n(uint64(n)))
}

// IntRange returns a uniform int in [lo, hi]. It panics if hi < lo.
func (r *Rand) IntRange(lo, hi int) int {
	if hi < lo {
		panic("rng: IntRange with hi < lo")
	}
	return lo + int(r.Uint64n(uint64(hi-lo)+1))
}

// Float64 returns a uniform float in [0, 1).
func (r *Rand) Float64() float64 {
	return float64(r.Uint64()>>11) / (1 << 53)
}

// Chance reports true with probability p. p <= 0 never draws a value and
// returns false; p >= 1 never draws and returns true. Not drawing at the
// extremes keeps streams aligned when a probability knob is switched off.
func (r *Rand) Chance(p float64) bool {
	if p <= 0 {
		return false
	}
	if p >= 1 {
		return true
	}
	return r.Float64() < p
}

// Duration returns a uniform duration in [lo, hi].
func (r *Rand) Duration(lo, hi time.Duration) time.Duration {
	if hi <= lo {
		return lo
	}
	return lo + time.Duration(r.Uint64n(uint64(hi-lo)+1))
}

// ExpDuration returns an exponentially distributed duration with the given
// mean, capped at limit (if limit > 0). It always draws one value.
func (r *Rand) ExpDuration(mean, limit time.Duration) time.Duration {
	return Exp(r.Uint64(), mean, limit)
}

// Exp maps 64 uniformly random bits to an exponentially distributed duration
// with the given mean, capped at limit (if limit > 0). A mean of zero or less
// yields zero.
//
// It works in integers because math.Log need not return the same bits on
// every platform: amd64 has its own assembly version, and on arm64 the
// compiler fuses multiplications and additions. A difference in the last bit
// would be enough to make a seed replay differently on another machine.
func Exp(bits64 uint64, mean, limit time.Duration) time.Duration {
	if mean <= 0 {
		return 0
	}
	// ln2 is the natural logarithm of 2 with 64 fractional bits.
	const ln2 = 0xb17217f7d1cf79ab
	// -ln(u) for u = bits64 / 2^64 has 56 fractional bits after this.
	n, _ := bits.Mul64(negLog2(bits64)<<16, ln2)
	hi, lo := bits.Mul64(uint64(mean), n)
	d := time.Duration(math.MaxInt64)
	if hi < 1<<55 {
		d = time.Duration(hi<<8 | lo>>56)
	}
	if limit > 0 && d > limit {
		d = limit
	}
	return d
}

// negLog2 returns -log2(x / 2^64) with 40 fractional bits. Zero counts as
// one, so the result is at most 64.
func negLog2(x uint64) uint64 {
	const fracBits = 40
	x = max(x, 1)
	lz := bits.LeadingZeros64(x)
	m := x << lz // the mantissa, in [1, 2) with 63 fractional bits
	var frac uint64
	for range fracBits {
		// Squaring the mantissa doubles its logarithm, which moves the next
		// binary digit in front of the point.
		hi, lo := bits.Mul64(m, m)
		carry := hi >> 63 // the square is 2 or more
		frac = frac<<1 | carry
		// Without a branch, because it would be mispredicted half the time.
		m = hi<<(carry^1) | lo>>63&(carry^1)
	}
	return uint64(lz+1)<<fracBits - frac
}

// Shuffle permutes n elements using swap (Fisher-Yates).
func (r *Rand) Shuffle(n int, swap func(i, j int)) {
	for i := n - 1; i > 0; i-- {
		swap(i, r.Intn(i+1))
	}
}

// Perm returns a random permutation of [0, n).
func (r *Rand) Perm(n int) []int {
	p := make([]int, n)
	for i := range p {
		p[i] = i
	}
	r.Shuffle(n, func(i, j int) { p[i], p[j] = p[j], p[i] })
	return p
}

// Read fills b with random bytes. It always returns len(b), nil, so a Rand
// can stand in for crypto/rand.Reader inside a simulation.
func (r *Rand) Read(b []byte) (int, error) {
	for i := 0; i < len(b); i += 8 {
		v := r.Uint64()
		for j := 0; j < 8 && i+j < len(b); j++ {
			b[i+j] = byte(v >> (8 * j))
		}
	}
	return len(b), nil
}

// Pick returns a uniformly chosen element of xs. It panics on an empty slice.
func Pick[T any](r *Rand, xs []T) T {
	return xs[r.Intn(len(xs))]
}

func splitmix64(x *uint64) uint64 {
	*x += 0x9e3779b97f4a7c15
	z := *x
	z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
	z = (z ^ (z >> 27)) * 0x94d049bb133111eb
	return z ^ (z >> 31)
}

func mix(a, b uint64) uint64 {
	x := a ^ bits.RotateLeft64(b, 32) ^ 0x6a09e667f3bcc909
	return splitmix64(&x)
}

func fnv1a(s string) uint64 {
	h := uint64(14695981039346656037)
	for i := 0; i < len(s); i++ {
		h ^= uint64(s[i])
		h *= 1099511628211
	}
	return h
}
