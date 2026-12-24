package shrink

import (
	"math/rand/v2"
	"slices"
	"testing"
	"time"
)

// tryOn returns a try function for a predicate, and counts how many candidates it
// was asked about up to the first good one.
func tryOn(good func([]int) bool, asked *int) func([][]int) int {
	return func(cands [][]int) int {
		for i, c := range cands {
			*asked++
			if good(c) {
				return i
			}
		}
		return -1
	}
}

func numbers(n int) []int {
	out := make([]int, n)
	for i := range out {
		out[i] = i
	}
	return out
}

func TestDDMinFindsWhatIsNeeded(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for range 2000 {
		items := numbers(r.IntN(60))
		need := []int{}
		for _, i := range items {
			if r.IntN(12) == 0 {
				need = append(need, i)
			}
		}
		asked := 0
		got := ddmin(items, tryOn(func(c []int) bool {
			for _, n := range need {
				if !slices.Contains(c, n) {
					return false
				}
			}
			return true
		}, &asked))
		if !slices.Equal(got, need) {
			t.Fatalf("got %v, want %v", got, need)
		}
		if !slices.Equal(items, numbers(len(items))) {
			t.Fatal("ddmin changed its input")
		}
		if limit := len(items)*len(items) + 4*len(items) + 1; asked > limit {
			t.Fatalf("%d candidates for %d items", asked, len(items))
		}
	}
}

// Whatever the predicate is, the result is good, in order, and cannot lose any
// single item.
func TestDDMinIsLocallyMinimal(t *testing.T) {
	for seed := range uint64(3000) {
		r := rand.New(rand.NewPCG(seed, 0))
		n := r.IntN(16)
		items := numbers(n)
		salt, mod := r.Uint64(), uint64(2+r.IntN(6))
		good := func(c []int) bool {
			if len(c) == n {
				return true
			}
			h := salt
			for _, i := range c {
				h = (h ^ uint64(i+1)) * 0x9E3779B97F4A7C15
				h ^= h >> 29
			}
			return h%mod == 0
		}
		asked := 0
		got := ddmin(items, tryOn(good, &asked))
		if !good(got) || !slices.IsSorted(got) || len(slices.Compact(slices.Clone(got))) != len(got) {
			t.Fatalf("seed %d: result %v", seed, got)
		}
		for i := range got {
			if c := slices.Delete(slices.Clone(got), i, i+1); good(c) {
				t.Fatalf("seed %d: %v is good without number %d", seed, got, i)
			}
		}
	}
}

func TestDDMinTriesTheSmallestFirst(t *testing.T) {
	first := true
	ddmin(numbers(8), func(cands [][]int) int {
		if first && (len(cands) != 1 || len(cands[0]) != 0) {
			t.Errorf("the first candidates are %v, want nothing at all", cands)
		}
		first = false
		if !slices.IsSortedFunc(cands, func(a, b []int) int { return len(a) - len(b) }) {
			t.Errorf("candidates %v are not in order of size", cands)
		}
		return -1
	})
	if got := ddmin(nil, func([][]int) int { t.Error("asked about nothing"); return 0 }); got != nil {
		t.Error(got)
	}
}

func TestEarlier(t *testing.T) {
	const ms = time.Millisecond
	for _, tt := range []struct {
		v, lo time.Duration
		want  []time.Duration
	}{
		{0, 0, nil},
		{5, 5, nil},
		{3, 5, nil},
		{1, 0, []time.Duration{0}},
		{ms, 0, []time.Duration{0, 120 * time.Microsecond, 250 * time.Microsecond, 500 * time.Microsecond, 750 * time.Microsecond, 870 * time.Microsecond}},
		{8 * ms, 0, []time.Duration{0, ms, 2 * ms, 4 * ms, 6 * ms, 7 * ms}},
		{1234567891, 0, []time.Duration{0, 150 * ms, 300 * ms, 610 * ms, 920 * ms, time.Second, 1200 * ms, 1230 * ms, 1234 * ms}},
	} {
		if got := earlier(tt.v, tt.lo); !slices.Equal(got, tt.want) {
			t.Errorf("earlier(%v, %v) = %v, want %v", tt.v, tt.lo, got, tt.want)
		}
	}
	r := rand.New(rand.NewPCG(3, 4))
	for range 20000 {
		lo := time.Duration(r.Int64N(1 << r.IntN(62)))
		v := time.Duration(r.Int64N(1<<62)) >> r.IntN(62)
		got := earlier(v, lo)
		if (len(got) == 0) != (v <= lo) {
			t.Fatalf("earlier(%v, %v) = %v", v, lo, got)
		}
		for i, d := range got {
			if d < lo || d >= v || i > 0 && d <= got[i-1] {
				t.Fatalf("earlier(%v, %v) = %v", v, lo, got)
			}
		}
	}
}

// Wherever the smallest good number is, fewer leads there in few rounds.
func TestFewer(t *testing.T) {
	for n := range 300 {
		list := fewer(n)
		if (len(list) == 0) != (n < 2) || !slices.IsSorted(list) {
			t.Fatalf("fewer(%d) = %v", n, list)
		}
		for limit := 1; limit < n; limit++ {
			at, rounds := n, 0
			for at > limit {
				i := slices.IndexFunc(fewer(at), func(m int) bool { return m >= limit })
				if i < 0 || fewer(at)[i] >= at {
					t.Fatalf("stuck at %d on the way from %d to %d", at, n, limit)
				}
				at = fewer(at)[i]
				rounds++
			}
			if at != limit || rounds > 9 {
				t.Fatalf("from %d to %d: arrived at %d in %d rounds", n, limit, at, rounds)
			}
		}
	}
}
