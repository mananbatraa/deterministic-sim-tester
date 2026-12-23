package abd

import (
	"context"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

func TestCorrectVersionIsLinearizable(t *testing.T) {
	t.Parallel()
	tgt := Target()
	var answered, unknown, busy int
	sum, err := sweep.Run(context.Background(), &tgt, sweep.Options{Seeds: 500}, func(r *target.Report) error {
		if r.Outcome != target.Pass || r.Result.Reason != sim.StopRequested {
			t.Errorf("seed %d: %s: %v %v", r.Spec.Seed, r.Outcome, r.Failure, r.Undecided)
		}
		answered += r.Counter("operations answered")
		unknown += r.Counter("operations unknown")
		if r.Result.Stats.Crashes > 0 {
			busy++
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d operations answered, %d unknown, crashes in %d of %d runs", answered, unknown, busy, sum.Seeds)
	// A test that never hits its faults proves nothing.
	if answered < 500*100 || unknown < 500*10 || busy < 200 {
		t.Error("too quiet")
	}
}

func TestFindsEveryBug(t *testing.T) {
	for _, bug := range Bugs() {
		t.Run(bug.String(), func(t *testing.T) {
			t.Parallel()
			tgt := Target()
			o := sweep.Options{Spec: target.Spec{Bug: bug.String()}, Seeds: 1000, StopAfter: 1}
			sum, err := sweep.Run(context.Background(), &tgt, o, func(r *target.Report) error {
				if r.Failure != nil {
					t.Logf("seed %d: %s", r.Spec.Seed, r.Failure.Detail)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if sum.Failed == 0 || sum.Unknown > 0 || sum.Oracles[0].Oracle != target.OracleLinearizability {
				t.Errorf("%+v", sum)
			}
		})
	}
}

func TestTagOrder(t *testing.T) {
	sorted := []Tag{{}, {0, 0, 1}, {0, 1, 0}, {1, 0, 0}, {1, 0, 1}, {1, 2, 0}, {2, 0, 0}, {1<<64 - 1, 0, 0}}
	for i, a := range sorted {
		for j, b := range sorted {
			if got := a.Compare(b); got < 0 != (i < j) || got > 0 != (i > j) {
				t.Errorf("%v against %v: %d", a, b, got)
			}
		}
	}
}

// probe sends messages one by one and keeps the answers.
type probe struct{ got []sim.Message }

func (p *probe) Start(sim.Context)                                  {}
func (p *probe) Timer(sim.Context, sim.TimerID, string)             {}
func (p *probe) Receive(_ sim.Context, _ sim.NodeID, m sim.Message) { p.got = append(p.got, m) }

func TestReplica(t *testing.T) {
	for _, bug := range []Bug{None, AckBeforeStore} {
		s, err := sim.New(sim.Config{})
		if err != nil {
			t.Fatal(err)
		}
		p := &probe{}
		r := s.AddNode("replica", func(sim.NodeID) sim.Node { return NewReplica(bug) })
		c := s.AddNode("probe", func(sim.NodeID) sim.Node { return p })
		low, high := Versioned{Tag{1, 5, 1}, "low"}, Versioned{Tag{1, 5, 2}, "high"}
		ask := []sim.Message{
			Query{1, "x"}, Store{2, "x", high}, Store{3, "x", low}, Store{4, "x", Versioned{high.Tag, "same tag"}}, Query{5, "y"}, Query{6, "x"},
		}
		for i, m := range ask {
			s.Invoke(time.Duration(i)*time.Second, c, "ask", func(ctx sim.Context, _ sim.Node) { ctx.Send(r, m) })
		}
		s.At(5500*time.Millisecond, "crash", func() { s.Crash(r); s.Restart(r) })
		s.Invoke(7*time.Second, c, "ask", func(ctx sim.Context, _ sim.Node) { ctx.Send(r, Query{7, "x"}) })
		if f := s.Run().Failure; f != nil {
			t.Fatal(f)
		}
		nothing := Versioned{Value: Initial}
		want := []sim.Message{
			Answer{1, nothing}, Answer{2, high}, Answer{3, high}, Answer{4, high}, Answer{5, nothing}, Answer{6, high},
		}
		for i, w := range want {
			if i >= len(p.got) || p.got[i] != w {
				t.Fatalf("%v: answers %v, want %v", bug, p.got, want)
			}
		}
		last := Answer{7, high}
		if bug == AckBeforeStore {
			last = Answer{7, nothing}
		}
		if got := p.got[len(p.got)-1]; got != last {
			t.Errorf("%v: after the crash %v, want %v", bug, got, last)
		}
	}
}

func TestMisuseFailsTheRun(t *testing.T) {
	load := Workload{Keys: []string{"x"}, Think: time.Millisecond, Retry: time.Second, Timeout: time.Second, Until: time.Second}
	for name, do := range map[string]func(s *sim.Sim){
		"garbage to a replica": func(s *sim.Sim) {
			s.Invoke(0, 0, "garbage", func(ctx sim.Context, _ sim.Node) { ctx.Send(0, "garbage") })
		},
		"garbage to a client": func(s *sim.Sim) {
			s.Invoke(0, 1, "garbage", func(ctx sim.Context, _ sim.Node) { ctx.Send(1, "garbage") })
		},
		"client restart": func(s *sim.Sim) {
			s.At(time.Millisecond, "crash", func() { s.Crash(1); s.Restart(1) })
		},
	} {
		s, err := sim.New(sim.Config{})
		if err != nil {
			t.Fatal(err)
		}
		rec := history.NewRecorder(s.Now)
		s.AddNode("replica", func(sim.NodeID) sim.Node { return NewReplica(None) })
		s.AddNode("client", func(sim.NodeID) sim.Node { return NewClient(None, []sim.NodeID{0}, load, rec) })
		do(s)
		if res := s.Run(); res.Failure == nil || res.Failure.Kind != sim.FailAssertion {
			t.Errorf("%s: failure = %v", name, res.Failure)
		}
	}
}

func TestBugNames(t *testing.T) {
	if None.String() != "none" || Bug(99).String() != "unknown" || Bug(99).About() != "" || None.About() == "" {
		t.Error("wrong names")
	}
}
