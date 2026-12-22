package wal

import (
	"bytes"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

const (
	ms     = time.Millisecond
	runEnd = 2 * time.Second
)

// scenario appends values of random sizes while the disk misbehaves and the
// node is crashed and killed. It ends with a healthy disk and one more power
// failure, after which everything acknowledged must be there.
func scenario(bug Bug, out **Checker) func(s *sim.Sim) error {
	return func(s *sim.Sim) error {
		ds, ok := disk.Of(s)
		if !ok {
			return fmt.Errorf("wrong disks %T", s.Disks())
		}
		check := NewChecker(s, 0)
		if out != nil {
			*out = check
		}
		id := s.AddNode("log", func(sim.NodeID) sim.Node { return New(bug, check) })

		load := s.Rand("load")
		for at := time.Duration(0); at < runEnd; at += load.Duration(0, 40*ms) {
			value := make([]byte, load.Intn(1500))
			for i := range value {
				value[i] = byte(load.Uint64())
			}
			s.Invoke(at, id, "append", func(ctx sim.Context, n sim.Node) { n.(*Log).Append(ctx, value) })
		}

		faults := s.Rand("faults")
		for range faults.Intn(5) {
			f := disk.Fault{Everywhere: true}
			switch faults.Intn(4) {
			case 0:
				f.SyncError = 0.5
			case 1:
				f.Full = true
			case 2:
				f.ReadError, f.WriteError = 0.3, 0.3
			case 3:
				f.Delay = faults.Duration(1, 100*ms)
			}
			from, lasts := faults.Duration(0, runEnd), faults.Duration(0, 300*ms)
			s.At(from, "inject", func() {
				fault, err := ds.Inject(f)
				if err != nil {
					panic(err)
				}
				s.At(from+lasts, "clear", func() { ds.Clear(fault) })
			})
		}
		for range faults.Intn(6) {
			at, down := faults.Duration(0, runEnd), faults.Duration(0, 50*ms)
			stop := s.Crash
			if faults.Chance(0.4) {
				stop = s.Kill
			}
			s.At(at, "stop", func() { stop(id) })
			s.At(at+down, "start", func() { s.Restart(id) })
		}
		s.At(2*runEnd, "final crash", func() { s.Crash(id); s.Restart(id) })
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
