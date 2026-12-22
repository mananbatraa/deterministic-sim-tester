package rng

import (
	"math"
	"slices"
	"testing"
	"time"
)

func TestSameSeedSameStream(t *testing.T) {
	a, b := New(42), New(42)
	for i := 0; i < 10_000; i++ {
		if x, y := a.Uint64(), b.Uint64(); x != y {
			t.Fatalf("draw %d differs: %d vs %d", i, x, y)
		}
	}
	if a.Draws() != 10_000 {
		t.Fatalf("Draws = %d, want 10000", a.Draws())
	}
}

func TestDifferentSeedsDiffer(t *testing.T) {
	a, b := New(1), New(2)
	same := 0
	for i := 0; i < 1000; i++ {
		if a.Uint64() == b.Uint64() {
			same++
		}
	}
	if same > 0 {
		t.Fatalf("%d identical draws between seeds 1 and 2", same)
	}
}

// Golden values pin the generator: changing the algorithm silently would
// break every saved repro file, so it must be a deliberate, visible change.
func TestGoldenValues(t *testing.T) {
	r := New(0)
	// Reference output of xoshiro256** seeded with SplitMix64(0).
	for i, want := range []uint64{0x99ec5f36cb75f2b4, 0xbf6e1f784956452a, 0x1a5f849d4933e6e0} {
		if got := r.Uint64(); got != want {
			t.Fatalf("value %d = %#x, want %#x", i, got, want)
		}
	}
}

func TestForkIsIndependentOfParentPosition(t *testing.T) {
	p1, p2 := New(7), New(7)
	for i := 0; i < 123; i++ {
		p2.Uint64()
	}
	c1, c2 := p1.Fork("net"), p2.Fork("net")
	for i := 0; i < 100; i++ {
		if c1.Uint64() != c2.Uint64() {
			t.Fatal("fork depends on parent position")
		}
	}
	if New(7).Fork("net").Uint64() == New(7).Fork("disk").Uint64() {
		t.Fatal("different fork names produced the same stream")
	}
	if New(7).Fork("net").Uint64() == New(8).Fork("net").Uint64() {
		t.Fatal("same name under different seeds produced the same stream")
	}
}

func TestUint64nUniformAndInRange(t *testing.T) {
	r := New(3)
	const n, draws = 7, 70_000
	var counts [n]int
	for i := 0; i < draws; i++ {
		v := r.Uint64n(n)
		if v >= n {
			t.Fatalf("out of range: %d", v)
		}
		counts[v]++
	}
	// Chi-squared with 6 degrees of freedom; 22.46 is the 0.999 quantile.
	exp := float64(draws) / n
	chi := 0.0
	for _, c := range counts {
		d := float64(c) - exp
		chi += d * d / exp
	}
	if chi > 22.46 {
		t.Fatalf("distribution looks biased: chi2=%.2f counts=%v", chi, counts)
	}
}

func TestIntRangeBounds(t *testing.T) {
	r := New(9)
	seen := map[int]bool{}
	for i := 0; i < 1000; i++ {
		v := r.IntRange(-2, 2)
		if v < -2 || v > 2 {
			t.Fatalf("out of range: %d", v)
		}
		seen[v] = true
	}
	if len(seen) != 5 {
		t.Fatalf("not all values seen: %v", seen)
	}
}

func TestFloat64Range(t *testing.T) {
	r := New(11)
	sum := 0.0
	for i := 0; i < 100_000; i++ {
		f := r.Float64()
		if f < 0 || f >= 1 {
			t.Fatalf("out of range: %v", f)
		}
		sum += f
	}
	if mean := sum / 100_000; math.Abs(mean-0.5) > 0.01 {
		t.Fatalf("mean %.4f far from 0.5", mean)
	}
}

func TestChanceExtremesDoNotDraw(t *testing.T) {
	r := New(5)
	if r.Chance(0) || !r.Chance(1) || r.Chance(-1) || !r.Chance(2) {
		t.Fatal("wrong result at extremes")
	}
	if r.Draws() != 0 {
		t.Fatalf("extremes drew %d values", r.Draws())
	}
}

func TestDurations(t *testing.T) {
	r := New(13)
	for i := 0; i < 1000; i++ {
		d := r.Duration(time.Millisecond, 5*time.Millisecond)
		if d < time.Millisecond || d > 5*time.Millisecond {
			t.Fatalf("Duration out of range: %v", d)
		}
		e := r.ExpDuration(10*time.Millisecond, 50*time.Millisecond)
		if e < 0 || e > 50*time.Millisecond {
			t.Fatalf("ExpDuration out of range: %v", e)
		}
	}
	if r.Duration(time.Second, time.Second) != time.Second {
		t.Fatal("degenerate range")
	}
}

func TestExpGolden(t *testing.T) {
	const mean = time.Hour
	for _, tt := range []struct {
		bits uint64
	}{{0}, {1}, {1 << 32}, {1 << 63}, {3 << 62}, {math.MaxUint64}} {
		got := Exp(tt.bits, mean, 0)
		u := math.Ldexp(float64(max(tt.bits, 1)), -64)
		want := -math.Log(u) * float64(mean)
		// 40 fractional bits of a logarithm, scaled by an hour in ns.
		if diff := math.Abs(float64(got) - want); diff > 10 {
			t.Errorf("Exp(%#x) = %d, want about %.0f", tt.bits, int64(got), want)
		}
	}
	// Exact values, because every platform must agree to the last bit.
	r := New(1)
	var got []time.Duration
	for range 4 {
		got = append(got, r.ExpDuration(mean, 0))
	}
	want := []time.Duration{1269034501463, 2351113797565, 1997790311664, 3377547567064}
	if !slices.Equal(got, want) {
		t.Errorf("got %d, want %d", got, want)
	}
}

func TestExpLimits(t *testing.T) {
	if d := Exp(5, 0, 0); d != 0 {
		t.Errorf("zero mean gave %v", d)
	}
	if d := Exp(5, -time.Second, 0); d != 0 {
		t.Errorf("negative mean gave %v", d)
	}
	if d := Exp(0, math.MaxInt64, 0); d != math.MaxInt64 {
		t.Errorf("overflow gave %v, want saturation", d)
	}
	if d := Exp(0, time.Second, 3*time.Second); d != 3*time.Second {
		t.Errorf("limit ignored: %v", d)
	}
	prev := time.Duration(math.MaxInt64)
	for i := range uint64(4096) {
		d := Exp(i<<52|1, time.Second, 0)
		if d < 0 || d > prev {
			t.Fatalf("not monotonic at %d: %v after %v", i, d, prev)
		}
		prev = d
	}
}

// The empirical distribution must match 1-exp(-x/mean) everywhere, not just on
// average (a Kolmogorov-Smirnov test at a far stricter level than 1%).
func TestExpDistribution(t *testing.T) {
	const n = 100_000
	r := New(23)
	xs := make([]time.Duration, n)
	for i := range xs {
		xs[i] = r.ExpDuration(time.Millisecond, 0)
	}
	slices.Sort(xs)
	worst := 0.0
	for i, x := range xs {
		cdf := 1 - math.Exp(-float64(x)/float64(time.Millisecond))
		worst = max(worst, math.Abs(cdf-float64(i)/n), math.Abs(cdf-float64(i+1)/n))
	}
	if limit := 1.63 / math.Sqrt(n); worst > limit {
		t.Fatalf("KS distance %.5f above %.5f", worst, limit)
	}
}

func BenchmarkExpDuration(b *testing.B) {
	r := New(1)
	for b.Loop() {
		r.ExpDuration(time.Millisecond, 0)
	}
}

func TestPermAndPick(t *testing.T) {
	r := New(17)
	p := r.Perm(50)
	seen := make([]bool, 50)
	for _, v := range p {
		if seen[v] {
			t.Fatalf("duplicate %d in perm", v)
		}
		seen[v] = true
	}
	xs := []string{"a", "b", "c"}
	got := map[string]bool{}
	for i := 0; i < 100; i++ {
		got[Pick(r, xs)] = true
	}
	if len(got) != 3 {
		t.Fatalf("Pick missed elements: %v", got)
	}
}

func TestReadIsDeterministic(t *testing.T) {
	a, b := make([]byte, 21), make([]byte, 21)
	if _, err := New(4).Read(a); err != nil {
		t.Fatal(err)
	}
	if _, err := New(4).Read(b); err != nil {
		t.Fatal(err)
	}
	if string(a) != string(b) {
		t.Fatal("Read not deterministic")
	}
}

func TestPanics(t *testing.T) {
	for name, f := range map[string]func(){
		"Uint64n(0)":    func() { New(1).Uint64n(0) },
		"Intn(0)":       func() { New(1).Intn(0) },
		"IntRange(2,1)": func() { New(1).IntRange(2, 1) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s did not panic", name)
				}
			}()
			f()
		}()
	}
}

func BenchmarkUint64(b *testing.B) {
	r := New(1)
	for i := 0; i < b.N; i++ {
		r.Uint64()
	}
}
