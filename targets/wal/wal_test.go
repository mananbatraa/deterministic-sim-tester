package wal

import (
	"bytes"
	"slices"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

func run(t testing.TB, spec target.Spec) target.Report {
	t.Helper()
	tgt := Target()
	rep, err := target.Execute(&tgt, spec, target.Options{})
	if err != nil {
		t.Fatal(err)
	}
	return rep
}

func TestCorrectLogNeverLosesAnything(t *testing.T) {
	t.Parallel()
	var total CheckerStats
	for seed := range uint64(1000) {
		rep := run(t, target.Spec{Seed: seed})
		if rep.Outcome != target.Pass {
			t.Fatalf("seed %d: %s: %v %v", seed, rep.Outcome, rep.Failure, rep.Undecided)
		}
		st := CheckerStats{
			Acked: rep.Counter("values acknowledged"), Recoveries: rep.Counter("recoveries"), Fatals: rep.Counter("fatal errors"),
		}
		if st.Acked == 0 || st.Recoveries < 2 {
			t.Errorf("seed %d: nothing happened: %+v", seed, st)
		}
		total.Acked += st.Acked
		total.Recoveries += st.Recoveries
		total.Fatals += st.Fatals
	}
	if total.Fatals < 200 {
		t.Errorf("faults hardly ever hit: %+v", total)
	}
	t.Logf("%+v", total)
}

func TestEveryPlantedBugIsFound(t *testing.T) {
	const seeds = 100
	for _, bug := range Bugs() {
		t.Run(bug.String(), func(t *testing.T) {
			t.Parallel()
			found, first := 0, uint64(0)
			for seed := range uint64(seeds) {
				rep := run(t, target.Spec{Seed: seed, Bug: bug.String()})
				if rep.Outcome == target.Pass {
					continue
				}
				if rep.Outcome != target.Fail || rep.Failure.Oracle != string(sim.FailAssertion) {
					t.Fatalf("seed %d: %s: %v %v", seed, rep.Outcome, rep.Failure, rep.Undecided)
				}
				if found++; found == 1 {
					first = seed
					t.Logf("seed %d: %v", seed, rep.Failure)
				}
			}
			t.Logf("%d of %d seeds find it, the first is %d", found, seeds, first)
			if found == 0 {
				t.Error("no seed finds the bug")
			}
		})
	}
}

// Without a second copy, a disk that lies or decays must lose data. If it did
// not, those faults would not do anything.
func TestSilentDamageBreaksEvenTheCorrectLog(t *testing.T) {
	for _, kind := range fault.DamagingKinds() {
		found := 0
		for seed := range uint64(50) {
			rep := run(t, target.Spec{Seed: seed, Kinds: []fault.Kind{fault.Crash, kind}})
			if f := rep.Failure; f != nil {
				if f.Oracle != string(sim.FailAssertion) {
					t.Fatalf("%s, seed %d: %v", kind, seed, f)
				}
				found++
			}
		}
		t.Logf("%s: %d of 50 seeds lose data", kind, found)
		if found < 5 {
			t.Errorf("%s: only %d of 50 seeds lose data", kind, found)
		}
	}
}

func TestRunsAreDeterministic(t *testing.T) {
	hashes := map[trace.Hash]bool{}
	tgt := Target()
	for seed := range uint64(50) {
		for _, bug := range []string{"", TrustCache.String()} {
			rep, err := target.Execute(&tgt, target.Spec{Seed: seed, Bug: bug}, target.Options{CheckDeterminism: true})
			if err != nil {
				t.Fatal(err)
			}
			if rep.Failure != nil && rep.Failure.Oracle == target.OracleDeterminism {
				t.Fatal(rep.Failure.Detail)
			}
			if bug == "" {
				hashes[rep.Result.Hash] = true
			}
		}
	}
	if len(hashes) != 50 {
		t.Errorf("50 seeds gave %d executions", len(hashes))
	}
}

func TestDecode(t *testing.T) {
	values := [][]byte{[]byte("one"), {}, []byte("three")}
	var data []byte
	for i, v := range values {
		data = append(data, encode(uint64(i)+1, v)...)
	}
	same := func(a, b [][]byte) bool { return slices.EqualFunc(a, b, bytes.Equal) }
	got, size := decode(data, true)
	if !same(got, values) || size != len(data) {
		t.Fatalf("decoded %q, %d bytes", got, size)
	}
	lastStart := len(data) - headerSize - len("three")
	for cut := lastStart; cut < len(data); cut++ {
		if got, size := decode(data[:cut], true); !same(got, values[:2]) || size != lastStart {
			t.Errorf("cut at %d: %q, %d bytes", cut, got, size)
		}
	}
	for bit := lastStart * 8; bit < len(data)*8; bit++ {
		bad := slices.Clone(data)
		bad[bit/8] ^= 1 << (bit % 8)
		if got, _ := decode(bad, true); !same(got, values[:2]) {
			t.Errorf("bit %d: %q", bit, got)
		}
	}
	if got, size := decode(append(slices.Clone(data), make([]byte, 100)...), true); !same(got, values) || size != len(data) {
		t.Errorf("zeros at the end: %q, %d", got, size)
	}
	if got, _ := decode(data[headerSize+3:], true); len(got) != 0 {
		t.Errorf("a log that starts with record 2: %q", got)
	}
}

func FuzzDecode(f *testing.F) {
	f.Add(encode(1, []byte("hello")))
	f.Add([]byte{0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 2})
	f.Fuzz(func(t *testing.T, data []byte) {
		decode(data, false)
		values, size := decode(data, true)
		var again []byte
		for i, v := range values {
			again = append(again, encode(uint64(i)+1, v)...)
		}
		if !bytes.Equal(again, data[:size]) {
			t.Errorf("%q decodes to %q", data, values)
		}
	})
}

func TestBugNames(t *testing.T) {
	seen := map[string]bool{None.String(): true}
	for _, b := range Bugs() {
		if seen[b.String()] || b.String() == "unknown" {
			t.Errorf("bug %d is called %q", b, b)
		}
		seen[b.String()] = true
	}
	if Bug(99).String() != "unknown" {
		t.Error("unknown bug has a name")
	}
}
