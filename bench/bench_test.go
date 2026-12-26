package bench

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"reflect"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets/pingpong"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// ticker is a target whose runs have ten events at least and last a virtual second.
// extra adds events, and says how many runs there have been.
func ticker(extra func(run int64) int) (*target.Target, *atomic.Int64) {
	var runs atomic.Int64
	return &target.Target{
		Name: "ticker", About: "for tests",
		Config: func() (sim.Config, error) { return sim.Config{}, nil },
		Setup: func(s *sim.Sim, _ *target.Gate) (target.Instance, error) {
			s.AddNode("n", func(sim.NodeID) sim.Node { return idle{} })
			n := 10
			if extra != nil {
				n += extra(runs.Load())
			}
			runs.Add(1)
			for i := range n {
				s.At(time.Duration(i), "work", func() {})
			}
			s.At(time.Second, "end", func() {})
			return target.Instance{Faults: fault.Profile{End: time.Second}}, nil
		},
	}, &runs
}

type idle struct{}

func (idle) Start(sim.Context)                            {}
func (idle) Receive(sim.Context, sim.NodeID, sim.Message) {}
func (idle) Timer(sim.Context, sim.TimerID, string)       {}

// steps is a clock that is read twice per round, and gives the rounds these lengths.
func steps(lengths ...time.Duration) clock {
	var now time.Duration
	reads := 0
	return func() time.Duration {
		if reads%2 == 1 {
			now += lengths[reads/2]
		} else {
			now += time.Hour // between the rounds, which nobody may count
		}
		reads++
		return now
	}
}

func TestSpeeds(t *testing.T) {
	tgt, runs := ticker(nil)
	// Rounds with 1 and with 2 workers take turns.
	now := steps(4*time.Second, 2*time.Second, 9*time.Second, 1*time.Second, 5*time.Second, 6*time.Second)
	res, err := run(context.Background(), tgt, Options{Seeds: 20, Workers: []int{1, 2}}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := runs.Load(); got != 1+2*DefaultRounds*20 {
		t.Errorf("%d runs", got)
	}
	w := res.Work
	if w.Seeds != 20 || w.Failed != 0 || w.Unknown != 0 || w.Virtual != 20*time.Second || w.Events < 200 || len(w.Digest) != 32 {
		t.Errorf("work: %+v", w)
	}
	if len(res.Speeds) != 2 {
		t.Fatalf("%d speeds", len(res.Speeds))
	}
	for i, want := range []Speed{
		{Workers: 1, Took: 5 * time.Second, Fastest: 4 * time.Second, Slowest: 9 * time.Second, SeedsPerSecond: 4, Compression: 4},
		{Workers: 2, Took: 2 * time.Second, Fastest: 1 * time.Second, Slowest: 6 * time.Second, SeedsPerSecond: 10, Compression: 10},
	} {
		got := res.Speeds[i]
		if perSeed := got.EventsPerSecond / got.SeedsPerSecond; math.Abs(perSeed-float64(w.Events)/20) > 1e-6 {
			t.Errorf("%d workers: %v events per seed", got.Workers, perSeed)
		}
		if got.AllocsPerEvent <= 0 || got.BytesPerEvent < got.AllocsPerEvent {
			t.Errorf("%d workers: %v allocations, %v bytes per event", got.Workers, got.AllocsPerEvent, got.BytesPerEvent)
		}
		got.EventsPerSecond, got.AllocsPerEvent, got.BytesPerEvent = 0, 0, 0
		if got != want {
			t.Errorf("got  %+v\nwant %+v", got, want)
		}
	}
}

// What was allocated before a round is not its cost.
func TestAllocationsAreThoseOfTheRound(t *testing.T) {
	garbage := make([][]*int, 1000)
	for i := range garbage {
		for j := range 1000 {
			garbage[i] = append(garbage[i], &j)
		}
	}
	tgt, _ := ticker(nil)
	res, err := Run(context.Background(), tgt, Options{Seeds: 20, Workers: []int{1}, Rounds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Speeds[0].AllocsPerEvent; got > 1000 { // a million objects are 4000 per event
		t.Errorf("%v allocations per event", got)
	}
	runtime.KeepAlive(garbage)
}

func TestMedianOfAnEvenNumberIsAMeasuredRound(t *testing.T) {
	tgt, _ := ticker(nil)
	res, err := run(context.Background(), tgt, Options{Seeds: 1, Workers: []int{1}, Rounds: 2}, steps(8*time.Second, 3*time.Second))
	if err != nil || res.Speeds[0].Took != 3*time.Second {
		t.Errorf("%+v, %v", res.Speeds, err)
	}
}

// A clock that stands still gives no infinity, which JSON could not say.
func TestNoTime(t *testing.T) {
	tgt, _ := ticker(nil)
	res, err := run(context.Background(), tgt, Options{Seeds: 1, Workers: []int{1}}, func() time.Duration { return 0 })
	if err != nil || res.Speeds[0].EventsPerSecond != 0 {
		t.Errorf("%+v, %v", res.Speeds, err)
	}
	if _, err := json.Marshal(res); err != nil {
		t.Error(err)
	}
}

// The work depends on the arguments alone, and says so if the seed changes.
func TestWorkIsDeterministic(t *testing.T) {
	tgt := pingpong.Target()
	work := func(seed uint64, workers ...int) Work {
		t.Helper()
		o := Options{Spec: target.Spec{Seed: seed}, Seeds: 6, Workers: workers, Rounds: 2}
		res, err := Run(context.Background(), &tgt, o)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range res.Speeds {
			if s.Took <= 0 || s.Fastest > s.Took || s.Took > s.Slowest || s.EventsPerSecond <= 0 {
				t.Errorf("impossible: %+v", s)
			}
		}
		return res.Work
	}
	a := work(1, 1, 3)
	if b := work(1, 2); a != b {
		t.Errorf("same seeds, other work:\n%+v\n%+v", a, b)
	}
	if b := work(2, 1); a.Digest == b.Digest {
		t.Error("other seeds, same digest")
	}
}

func TestLeaksAreFound(t *testing.T) {
	tgt, _ := ticker(func(run int64) int { return int(run / 5) })
	_, err := Run(context.Background(), tgt, Options{Seeds: 3, Workers: []int{1}})
	if !errors.Is(err, ErrNotDeterministic) {
		t.Errorf("got %v", err)
	}
}

func TestErrors(t *testing.T) {
	tgt, _ := ticker(nil)
	for name, tt := range map[string]struct {
		o    Options
		want string
	}{
		"no seeds":  {Options{}, "no seeds"},
		"workers":   {Options{Seeds: 1, Workers: []int{1, 0}}, "0 workers"},
		"rounds":    {Options{Seeds: 1, Rounds: -1}, "rounds"},
		"a trace":   {Options{Seeds: 1, Run: target.Options{Trace: trace.SinkFunc(func(trace.Event) {})}}, "traced"},
		"other bug": {Options{Seeds: 1, Spec: target.Spec{Bug: "x"}}, `"x"`},
	} {
		if _, err := Run(context.Background(), tgt, tt.o); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v", name, err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Run(ctx, tgt, Options{Seeds: 5}); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

func TestDefaultWorkers(t *testing.T) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	if got := DefaultWorkers(); !reflect.DeepEqual(got, []int{1}) {
		t.Errorf("one core: %v", got)
	}
	runtime.GOMAXPROCS(3)
	if got := DefaultWorkers(); !reflect.DeepEqual(got, []int{1, 3}) {
		t.Errorf("three cores: %v", got)
	}
}
