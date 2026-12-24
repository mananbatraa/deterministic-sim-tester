package sweep_test

import (
	"context"
	"errors"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// simple returns a target whose outcome is a function of the seed: 1 in 5 fails
// and 1 in 7 is undecided. Lower seeds take longer than the ones after them.
func simple() *target.Target {
	return &target.Target{
		Name: "simple", About: "for tests",
		Config: func() (sim.Config, error) { return sim.Config{MaxTime: time.Second}, nil },
		Setup: func(s *sim.Sim, _ *target.Gate) (target.Instance, error) {
			s.AddNode("n", func(sim.NodeID) sim.Node { return idle{} })
			seed := s.Seed()
			for i := range (100 - seed%100) * 20 {
				s.At(time.Duration(i), "work", func() {})
			}
			s.AfterEvent([]string{"even", "odd"}[seed%2], func() error {
				if seed%5 == 3 && s.Now() > 0 {
					return errors.New("unlucky seed")
				}
				return nil
			})
			s.At(time.Millisecond, "end", func() {})
			if seed%7 == 2 {
				s.At(time.Hour, "too late", func() {})
			}
			return target.Instance{Faults: fault.Profile{End: time.Millisecond}}, nil
		},
	}
}

type idle struct{}

func (idle) Start(sim.Context)                            {}
func (idle) Receive(sim.Context, sim.NodeID, sim.Message) {}
func (idle) Timer(sim.Context, sim.TimerID, string)       {}

func collect(t *testing.T, tgt *target.Target, o sweep.Options) ([]target.Report, sweep.Summary) {
	t.Helper()
	var reports []target.Report
	sum, err := sweep.Run(context.Background(), tgt, o, func(r *target.Report) error {
		reports = append(reports, *r)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return reports, sum
}

func TestReportsAndSummary(t *testing.T) {
	const from, seeds = 1000, 210
	o := sweep.Options{Spec: target.Spec{Seed: from}, Seeds: seeds, Workers: 8}
	reports, sum := collect(t, simple(), o)
	want := sweep.Summary{Seeds: seeds}
	even, odd := sweep.OracleCount{Oracle: "invariant: even"}, sweep.OracleCount{Oracle: "invariant: odd"}
	if len(reports) != seeds {
		t.Fatalf("%d reports", len(reports))
	}
	for i := range reports {
		r, seed := &reports[i], uint64(from+i)
		if r.Spec.Seed != seed || r.Result.Seed != seed {
			t.Fatalf("report %d is about seed %d", i, r.Spec.Seed)
		}
		expect := target.Pass
		switch {
		case seed%5 == 3:
			expect = target.Fail
			want.Failed++
			c := &even
			if seed%2 == 1 {
				c = &odd
			}
			if c.Count++; c.Count == 1 {
				c.First = seed
			}
		case seed%7 == 2:
			expect = target.Unknown
			want.Unknown++
		default:
			want.Passed++
		}
		if r.Outcome != expect {
			t.Errorf("seed %d: %s, want %s", seed, r.Outcome, expect)
		}
		want.Events += r.Result.Events
		want.Virtual += r.Result.Time
	}
	want.Oracles = []sweep.OracleCount{even, odd} // as many of both
	if !reflect.DeepEqual(sum, want) {
		t.Errorf("got  %+v\nwant %+v", sum, want)
	}
	if sum.Virtual == 0 || even.Count != odd.Count {
		t.Error("the test does not test what it should")
	}
}

// The most frequent oracle comes first, wherever it shows up.
func TestOraclesAreSortedByFrequency(t *testing.T) {
	// Seeds 8, 13, ..., 23: 8 and 18 are even, 13 and 23 odd. From 9 on, odd leads.
	_, sum := collect(t, simple(), sweep.Options{Spec: target.Spec{Seed: 8}, Seeds: 6, Workers: 1})
	if len(sum.Oracles) != 2 || sum.Oracles[0].Oracle != "invariant: even" {
		t.Errorf("oracles %+v", sum.Oracles)
	}
	_, sum = collect(t, simple(), sweep.Options{Spec: target.Spec{Seed: 18}, Seeds: 16, Workers: 1})
	if len(sum.Oracles) != 2 || sum.Oracles[0] != (sweep.OracleCount{Oracle: "invariant: odd", Count: 2, First: 23}) && sum.Oracles[0].Count < sum.Oracles[1].Count {
		t.Errorf("oracles %+v", sum.Oracles)
	}
	_, sum = collect(t, simple(), sweep.Options{Spec: target.Spec{Seed: 9}, Seeds: 15, Workers: 1}) // 13 odd, 18 even, 23 odd
	if want := []sweep.OracleCount{{"invariant: odd", 2, 13}, {"invariant: even", 1, 18}}; !reflect.DeepEqual(sum.Oracles, want) {
		t.Errorf("oracles %+v, want %+v", sum.Oracles, want)
	}
	_, sum = collect(t, simple(), sweep.Options{Spec: target.Spec{Seed: 4}, Seeds: 15, Workers: 1}) // 8 even, 13 odd, 18 even
	if want := []sweep.OracleCount{{"invariant: even", 2, 8}, {"invariant: odd", 1, 13}}; !reflect.DeepEqual(sum.Oracles, want) {
		t.Errorf("oracles %+v, want %+v", sum.Oracles, want)
	}
	_, sum = collect(t, simple(), sweep.Options{Spec: target.Spec{Seed: 10}, Seeds: 35, Workers: 1}) // 13 18 23 28 33 38 43: odd overtakes
	if sum.Oracles[0].Oracle != "invariant: odd" || sum.Oracles[0].Count != 4 {
		t.Errorf("oracles %+v", sum.Oracles)
	}
}

// How many workers there are makes no difference, for a real target too.
func TestWorkersDoNotMatter(t *testing.T) {
	abd, err := targets.Find("abd")
	if err != nil {
		t.Fatal(err)
	}
	o := sweep.Options{Spec: target.Spec{Bug: "no-write-back", Seed: 5}, Seeds: 40, Workers: 1}
	reports, sum := collect(t, abd, o)
	if sum.Failed == 0 || sum.Passed == 0 {
		t.Fatalf("not a good sample: %+v", sum)
	}
	for _, workers := range []int{0, 3, 100} {
		o.Workers = workers
		r, s := collect(t, abd, o)
		if !reflect.DeepEqual(r, reports) || !reflect.DeepEqual(s, sum) {
			t.Errorf("%d workers give something else than one: %+v", workers, s)
		}
	}
}

func TestStopAfter(t *testing.T) {
	for _, workers := range []int{1, 8} {
		reports, sum := collect(t, simple(), sweep.Options{Seeds: 1 << 60, Workers: workers, StopAfter: 3})
		if len(reports) != 14 || sum.Failed != 3 || sum.Seeds != 14 { // 3, 8 and 13
			t.Errorf("%d workers: %d reports, %+v", workers, len(reports), sum)
		}
	}
}

func TestEachCanStopTheSweep(t *testing.T) {
	enough := errors.New("enough")
	n := 0
	sum, err := sweep.Run(context.Background(), simple(), sweep.Options{Seeds: 1 << 60}, func(*target.Report) error {
		if n++; n == 20 {
			return enough
		}
		return nil
	})
	if !errors.Is(err, enough) || n != 20 || sum.Seeds != 20 {
		t.Errorf("%v after %d reports, %+v", err, n, sum)
	}
}

func TestCancel(t *testing.T) {
	for _, workers := range []int{1, 8} {
		ctx, cancel := context.WithCancel(context.Background())
		last := uint64(0)
		sum, err := sweep.Run(ctx, simple(), sweep.Options{Seeds: 1 << 60, Workers: workers}, func(r *target.Report) error {
			if last = r.Spec.Seed; last == 30 {
				cancel()
			}
			return nil
		})
		if !errors.Is(err, context.Canceled) || last < 30 || sum.Seeds != last+1 {
			t.Errorf("%d workers: %v after seed %d, %+v", workers, err, last, sum)
		}
		sum, err = sweep.Run(ctx, simple(), sweep.Options{Seeds: 1 << 60}, nil)
		if !errors.Is(err, context.Canceled) || sum.Seeds > 100 {
			t.Errorf("cancelled before it began: %v, %+v", err, sum)
		}
	}
}

func TestErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		o    sweep.Options
		want string
	}{
		{"no seeds", sweep.Options{}, "no seeds"},
		{"too many seeds", sweep.Options{Spec: target.Spec{Seed: math.MaxUint64}, Seeds: 2}, "more than there are"},
		{"workers", sweep.Options{Seeds: 1, Workers: -1}, "negative"},
		{"stop after", sweep.Options{Seeds: 1, StopAfter: -1}, "negative"},
		{"trace", sweep.Options{Seeds: 1, Run: target.Options{Trace: &trace.Recorder{}}}, "cannot be traced"},
		{"error of a run", sweep.Options{Seeds: 100, Spec: target.Spec{Bug: "z"}}, "no planted bugs"},
	} {
		if _, err := sweep.Run(context.Background(), simple(), tt.o, nil); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: error %v, want %q", tt.name, err, tt.want)
		}
	}
	// The very last seeds work.
	reports, _ := collect(t, simple(), sweep.Options{Spec: target.Spec{Seed: math.MaxUint64 - 2}, Seeds: 3})
	if len(reports) != 3 || reports[2].Spec.Seed != math.MaxUint64 {
		t.Errorf("%d reports up to the last seed", len(reports))
	}
}
