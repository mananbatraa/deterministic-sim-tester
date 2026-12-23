package election

import (
	"context"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

func TestCorrectVersionHasOneLeaderPerTerm(t *testing.T) {
	t.Parallel()
	tgt := Target()
	var terms, led, crashes int
	sum, err := sweep.Run(context.Background(), &tgt, sweep.Options{Seeds: 1000}, func(r *target.Report) error {
		if r.Outcome != target.Pass || r.Result.Reason != sim.StopRequested {
			t.Errorf("seed %d: %s: %v %v", r.Spec.Seed, r.Outcome, r.Failure, r.Undecided)
		}
		terms += r.Counter("terms")
		led += r.Counter("terms with a leader")
		crashes += int(r.Result.Stats.Crashes)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d terms, %d with a leader, %d crashes in %d runs", terms, led, crashes, sum.Seeds)
	// A test that never hits its faults proves nothing.
	if led < 1000*3 || terms < led*5/4 || crashes < 1000 {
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
					t.Logf("seed %d: %v", r.Spec.Seed, r.Failure)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if sum.Failed == 0 || sum.Unknown > 0 || sum.Oracles[0].Oracle != "invariant: one leader per term" {
				t.Errorf("%+v", sum)
			}
		})
	}
}

// voter is driven by hand: it receives messages from a peer and shows its
// answers.
func voter(t *testing.T, bug Bug, script func(s *sim.Sim, say func(at time.Duration, m sim.Message))) []sim.Message {
	t.Helper()
	s, err := sim.New(sim.Config{MaxTime: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	var got []sim.Message
	s.AddNode("voter", func(sim.NodeID) sim.Node { return NewNode(bug) })
	for range 2 { // two candidates: nodes 1 and 2
		s.AddNode("candidate", func(sim.NodeID) sim.Node { return listener{&got} })
	}
	from := sim.NodeID(1)
	script(s, func(at time.Duration, m sim.Message) {
		id := from
		s.Invoke(at, id, "say", func(ctx sim.Context, _ sim.Node) { ctx.Send(0, m) })
		from = 3 - from // take turns
	})
	s.RunUntil(180 * time.Millisecond) // before it stands itself
	if s.Err() != nil {
		t.Fatal(s.Err())
	}
	return got
}

type listener struct{ got *[]sim.Message }

func (l listener) Start(sim.Context)                                  {}
func (l listener) Timer(sim.Context, sim.TimerID, string)             {}
func (l listener) Receive(_ sim.Context, _ sim.NodeID, m sim.Message) { *l.got = append(*l.got, m) }

func TestOneVotePerTerm(t *testing.T) {
	const ms = time.Millisecond
	script := func(restart bool) func(s *sim.Sim, say func(time.Duration, sim.Message)) {
		return func(s *sim.Sim, say func(time.Duration, sim.Message)) {
			say(0, RequestVote{5})
			if restart {
				s.At(20*ms, "crash", func() { s.Crash(0); s.Restart(0) })
			}
			say(40*ms, RequestVote{5}) // the rival
			say(60*ms, RequestVote{5}) // the first again
			say(80*ms, RequestVote{4}) // too old
			say(100*ms, RequestVote{6})
		}
	}
	check := func(name string, got []sim.Message, want ...sim.Message) {
		t.Helper()
		if len(got) != len(want) {
			t.Fatalf("%s: answers %v, want %v", name, got, want)
		}
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("%s: answer %d is %v, want %v", name, i, got[i], want[i])
			}
		}
	}
	correct := []sim.Message{Vote{5, true}, Vote{5, false}, Vote{5, true}, Vote{5, false}, Vote{6, true}}
	check("correct", voter(t, None, script(false)), correct...)
	check("correct with a crash", voter(t, None, script(true)), correct...)
	check("forgetful", voter(t, ForgetVote, script(true)), Vote{5, true}, Vote{5, true}, Vote{5, false}, Vote{5, false}, Vote{6, true})
}

func TestRejectsForeignMessages(t *testing.T) {
	s, err := sim.New(sim.Config{MaxTime: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	s.AddNode("node", func(sim.NodeID) sim.Node { return NewNode(None) })
	s.Invoke(0, 0, "garbage", func(ctx sim.Context, _ sim.Node) { ctx.Send(0, "garbage") })
	if f := s.Run().Failure; f == nil || f.Kind != sim.FailAssertion {
		t.Errorf("failure %v", f)
	}
}

func TestNames(t *testing.T) {
	if None.String() != "none" || Bug(99).String() != "unknown" || Bug(99).About() != "" || None.About() == "" {
		t.Error("wrong names of bugs")
	}
	if Follower.String() != "follower" || Leader.String() != "leader" || Role(9).String() != "unknown" {
		t.Error("wrong names of roles")
	}
}
