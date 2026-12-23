package wal

import (
	"bytes"
	"slices"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

const (
	ms     = time.Millisecond
	healed = 2 * time.Second // the end of all faults
	// The end of the workload. Syncs that began before healing keep their delay
	// and queue behind each other, so recovery can take seconds.
	runEnd = 12 * time.Second
)

// scenario appends values of random sizes while a random mix of faults hits the
// disk and the node. When they are over the log must take values again. It ends
// with one more power failure, after which everything acknowledged must be there.
func scenario(bug Bug, out **Checker) func(s *sim.Sim) error {
	// Kinds that damage data silently are left out: a single copy cannot
	// survive them.
	return scenarioWith(bug, out, fault.Profile{End: healed})
}

func scenarioWith(bug Bug, out **Checker, faults fault.Profile) func(s *sim.Sim) error {
	return func(s *sim.Sim) error {
		check := NewChecker(s, 0)
		if out != nil {
			*out = check
		}
		id := s.AddNode("log", func(sim.NodeID) sim.Node { return New(bug, check) })

		load := s.Rand("load")
		for at := time.Duration(0); at < runEnd; {
			value := make([]byte, load.Intn(1500))
			for i := range value {
				value[i] = byte(load.Uint64())
			}
			s.Invoke(at, id, "append", func(ctx sim.Context, n sim.Node) { n.(*Log).Append(ctx, value) })
			gap := 40 * ms
			if at > healed {
				gap = time.Second
			}
			at += load.Duration(0, gap)
		}

		if _, err := fault.Unleash(s, faults); err != nil {
			return err
		}
		before := 0
		s.At(healed, "note progress", func() { before = check.Stats().Acked })
		invariant.New(s).Eventually("the log works after healing", healed+1, runEnd-healed, func() error {
			if check.Stats().Acked == before {
				return invariant.ErrNotYet
			}
			return nil
		})
		s.At(runEnd+healed, "final crash", func() { s.Crash(id); s.Restart(id) })
		return nil
	}
}

func config(t testing.TB, seed uint64) sim.Config {
	t.Helper()
	f, err := disk.New(disk.HDD())
	if err != nil {
		t.Fatal(err)
	}
	return sim.Config{Seed: seed, Disk: f}
}

func run(t testing.TB, seed uint64, bug Bug) (sim.Result, CheckerStats) {
	t.Helper()
	s, err := sim.New(config(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	var c *Checker
	if err := scenario(bug, &c)(s); err != nil {
		t.Fatal(err)
	}
	return s.Run(), c.Stats()
}

func TestCorrectLogNeverLosesAnything(t *testing.T) {
	t.Parallel()
	var total CheckerStats
	for seed := range uint64(1000) {
		res, st := run(t, seed, None)
		if res.Failure != nil {
			t.Fatalf("seed %d: %v\n%s", seed, res.Failure, res.Failure.Stack)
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
				res, _ := run(t, seed, bug)
				if res.Failure == nil {
					continue
				}
				if res.Failure.Kind != sim.FailAssertion {
					t.Fatalf("seed %d: %v", seed, res.Failure)
				}
				if found++; found == 1 {
					first = seed
					t.Logf("seed %d: %v", seed, res.Failure)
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
			s, err := sim.New(config(t, seed))
			if err != nil {
				t.Fatal(err)
			}
			profile := fault.Profile{End: healed, Kinds: []fault.Kind{fault.Crash, kind}, Steady: true, MaxDamaged: 1}
			if err := scenarioWith(None, nil, profile)(s); err != nil {
				t.Fatal(err)
			}
			if f := s.Run().Failure; f != nil {
				if f.Kind != sim.FailAssertion {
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
	for seed := range uint64(50) {
		for _, bug := range []Bug{None, TrustCache} {
			res, err := sim.CheckDeterminism(config(t, seed), scenario(bug, nil))
			if err != nil {
				t.Fatal(err)
			}
			if bug == None {
				hashes[res.Hash] = true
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
