package lease

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

func TestCorrectVersionLosesNoUpdate(t *testing.T) {
	t.Parallel()
	tgt := Target()
	var updates, leases, refused, late int
	_, err := sweep.Run(context.Background(), &tgt, sweep.Options{Seeds: 1000}, func(r *target.Report) error {
		if r.Outcome != target.Pass || r.Result.Reason != sim.StopRequested {
			t.Errorf("seed %d: %s: %v %v", r.Spec.Seed, r.Outcome, r.Failure, r.Undecided)
		}
		updates += r.Counter("updates")
		leases += r.Counter("leases")
		refused += r.Counter("requests refused")
		for i := range r.History {
			if r.History[i].Note == "the lease ran out" {
				late++
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%d leases, %d updates, %d leases ran out, %d requests refused", leases, updates, late, refused)
	// A test in which nobody ever comes too late proves nothing.
	if updates < 1000*20 || late < 1000 || refused < 50 {
		t.Error("too quiet")
	}
}

func TestFindsEveryBug(t *testing.T) {
	oracles := map[Bug]string{
		NoFencing: target.OracleLinearizability, FenceWrites: target.OracleLinearizability,
		ForgetFence: target.OracleLinearizability, ForgetToken: "invariant: every token belongs to one lease",
	}
	for _, bug := range Bugs() {
		t.Run(bug.String(), func(t *testing.T) {
			t.Parallel()
			tgt := Target()
			spec := target.Spec{Bug: bug.String()}
			sum, err := sweep.Run(context.Background(), &tgt, sweep.Options{Spec: spec, Seeds: 1000, StopAfter: 1}, func(r *target.Report) error {
				if r.Failure != nil {
					t.Logf("seed %d: %s\n%s", r.Spec.Seed, r.Failure, r.Failure.Detail)
				}
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if sum.Failed == 0 || sum.Unknown > 0 || sum.Oracles[0].Oracle != oracles[bug] {
				t.Errorf("%+v", sum)
			}
		})
	}
}

// listener sends what it is told and keeps the answers.
type listener struct{ got []sim.Message }

func (l *listener) Start(sim.Context)                                  {}
func (l *listener) Timer(sim.Context, sim.TimerID, string)             {}
func (l *listener) Receive(_ sim.Context, _ sim.NodeID, m sim.Message) { l.got = append(l.got, m) }

// step is a message from client 1 or 2 to node 0, or a crash of node 0.
type step struct {
	at    time.Duration
	from  sim.NodeID
	msg   sim.Message
	crash bool
}

// play returns the answers that clients 1 and 2 get.
func play(t *testing.T, node sim.Node, again func() sim.Node, steps []step) (one, two []sim.Message) {
	t.Helper()
	s, err := sim.New(sim.Config{})
	if err != nil {
		t.Fatal(err)
	}
	s.AddNode("server", func(sim.NodeID) sim.Node {
		n := node
		node = again()
		return n
	})
	a, b := &listener{}, &listener{}
	s.AddNode("one", func(sim.NodeID) sim.Node { return a })
	s.AddNode("two", func(sim.NodeID) sim.Node { return b })
	for _, st := range steps {
		if st.crash {
			s.At(st.at, "crash", func() { s.Crash(0); s.Restart(0) })
			continue
		}
		s.Invoke(st.at, st.from, "say", func(ctx sim.Context, _ sim.Node) { ctx.Send(0, st.msg) })
	}
	if f := s.Run().Failure; f != nil {
		t.Fatal(f)
	}
	return a.got, b.got
}

func TestLocker(t *testing.T) {
	const ms = time.Millisecond
	steps := []step{
		{at: 0, from: 1, msg: Acquire{1}},
		{at: 20 * ms, from: 2, msg: Acquire{1}},  // taken
		{at: 40 * ms, from: 1, msg: Acquire{1}},  // an old copy
		{at: 60 * ms, from: 1, msg: Acquire{2}},  // the owner did not get the answer
		{at: 80 * ms, from: 1, msg: Release{1}},  // about the lease before
		{at: 100 * ms, from: 2, msg: Acquire{2}}, // still taken
		{at: 120 * ms, from: 1, msg: Release{2}},
		{at: 140 * ms, from: 2, msg: Acquire{3}},
		{at: 160*ms + Term, from: 1, msg: Acquire{3}}, // the lease has run out
		{at: 200*ms + Term, crash: true},
		{at: 220*ms + Term, from: 2, msg: Acquire{4}},   // somebody may still have it
		{at: 220*ms + 2*Term, from: 2, msg: Acquire{5}}, // now nobody can
	}
	for bug, last := range map[Bug]uint64{None: 5, ForgetToken: 1} {
		one, two := play(t, NewLocker(bug), func() sim.Node { return NewLocker(bug) }, steps)
		if want := []sim.Message{Grant{1, 1}, Grant{2, 2}, Grant{3, 4}}; !reflect.DeepEqual(one, want) {
			t.Errorf("%v: client 1 got %v, want %v", bug, one, want)
		}
		if want := []sim.Message{Grant{3, 3}, Grant{5, last}}; !reflect.DeepEqual(two, want) {
			t.Errorf("%v: client 2 got %v, want %v", bug, two, want)
		}
	}
}

func TestStorage(t *testing.T) {
	const ms = time.Millisecond
	steps := []step{
		{at: 0, from: 1, msg: ReadFile{1}},
		{at: 20 * ms, from: 1, msg: WriteFile{1, "a"}},
		{at: 40 * ms, from: 1, msg: WriteFile{1, "a"}}, // again
		{at: 60 * ms, from: 1, msg: ReadFile{3}},
		{at: 80 * ms, from: 2, msg: WriteFile{2, "late"}}, // after a read with a higher token
		{at: 100 * ms, from: 2, msg: ReadFile{2}},
		{at: 120 * ms, crash: true},
		{at: 140 * ms, from: 2, msg: WriteFile{2, "later"}},
		{at: 160 * ms, from: 1, msg: ReadFile{3}},
	}
	refused, done := Refused{2}, Written{2}
	for _, tt := range []struct {
		bug  Bug
		end  string
		want []sim.Message // for the late client
	}{
		{None, "a", []sim.Message{refused, refused, refused}},
		{NoFencing, "late", []sim.Message{done, File{2, "late"}, done}}, // the same token: a copy
		{FenceWrites, "late", []sim.Message{done, File{2, "late"}, done}},
		{ForgetFence, "later", []sim.Message{refused, refused, done}},
	} {
		one, two := play(t, NewStorage(tt.bug), func() sim.Node { return NewStorage(tt.bug) }, steps)
		if want := []sim.Message{File{1, Initial}, Written{1}, Written{1}, File{3, "a"}, File{3, tt.end}}; !reflect.DeepEqual(one, want) {
			t.Errorf("%v: client 1 got %v, want %v", tt.bug, one, want)
		}
		if !reflect.DeepEqual(two, tt.want) {
			t.Errorf("%v: client 2 got %v, want %v", tt.bug, two, tt.want)
		}
	}
}

func TestRejectsForeignMessages(t *testing.T) {
	for name, node := range map[string]sim.Node{
		"locker": NewLocker(None), "storage": NewStorage(None), "client": NewClient(1, 2, Workload{}, history.NewRecorder(nil), Watch{}),
	} {
		s, err := sim.New(sim.Config{})
		if err != nil {
			t.Fatal(err)
		}
		s.AddNode(name, func(sim.NodeID) sim.Node { return node })
		s.Invoke(0, 0, "garbage", func(ctx sim.Context, _ sim.Node) { ctx.Send(0, "garbage") })
		if f := s.Run().Failure; f == nil || f.Kind != sim.FailAssertion {
			t.Errorf("%s: failure %v", name, f)
		}
	}
}

func TestBugNames(t *testing.T) {
	if None.String() != "none" || Bug(99).String() != "unknown" || Bug(99).About() != "" || None.About() == "" {
		t.Error("wrong names")
	}
}

// talk runs one client against a service that is played by answer, which returns
// what to send back and after how long. Messages take no time.
func talk(t *testing.T, answer func(sim.Message) (sim.Message, time.Duration), prepare func(*sim.Sim)) (history.History, []sim.Message) {
	t.Helper()
	network, err := net.New(net.Config{})
	if err != nil {
		t.Fatal(err)
	}
	s, err := sim.New(sim.Config{Network: network, MaxTime: 2 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	service := &player{s: s, answer: answer}
	rec := history.NewRecorder(s.Now)
	s.AddNode("service", func(sim.NodeID) sim.Node { return service })
	load := Workload{Work: 1, Retry: time.Minute, Until: time.Millisecond}
	s.AddNode("client", func(sim.NodeID) sim.Node { return NewClient(0, 0, load, rec, Watch{}) })
	if prepare != nil {
		prepare(s)
	}
	if f := s.Run().Failure; f != nil {
		t.Fatal(f)
	}
	return rec.History(), service.got
}

type player struct {
	listener
	s      *sim.Sim
	answer func(sim.Message) (sim.Message, time.Duration)
}

func (p *player) Receive(ctx sim.Context, from sim.NodeID, m sim.Message) {
	p.listener.Receive(ctx, from, m)
	if reply, wait := p.answer(m); reply != nil {
		p.s.Invoke(p.s.Now()+wait, ctx.ID(), "answer", func(ctx sim.Context, _ sim.Node) { ctx.Send(from, reply) })
	}
}

func TestClient(t *testing.T) {
	const ms = time.Millisecond
	grant := func(m sim.Message) sim.Message { return Grant{Seq: m.(Acquire).Seq, Token: 7} }

	t.Run("a refused write is not a failed one", func(t *testing.T) {
		h, _ := talk(t, func(m sim.Message) (sim.Message, time.Duration) {
			switch m.(type) {
			case Acquire:
				return grant(m), ms
			case ReadFile:
				return File{7, "a"}, 0
			}
			return Refused{7}, 0
		}, nil)
		if len(h) != 2 || h[0].Outcome != history.OK || h[1].Outcome != history.Info || h[1].Note != "refused" {
			t.Errorf("history\n%v", h)
		}
	})
	t.Run("a refused read is", func(t *testing.T) {
		h, _ := talk(t, func(m sim.Message) (sim.Message, time.Duration) {
			if _, ok := m.(Acquire); ok {
				return grant(m), ms
			}
			return Refused{7}, 0
		}, nil)
		if len(h) != 1 || h[0].Outcome != history.Fail {
			t.Errorf("history\n%v", h)
		}
	})
	t.Run("answers about earlier leases do not matter", func(t *testing.T) {
		h, _ := talk(t, func(m sim.Message) (sim.Message, time.Duration) {
			switch m.(type) {
			case Acquire:
				return grant(m), ms
			case ReadFile:
				return Refused{6}, 0
			}
			return nil, 0
		}, nil)
		if len(h) != 1 || h[0].Outcome != history.Info || h[0].Note != "the lease ran out" {
			t.Errorf("history\n%v", h)
		}
	})
	t.Run("the lease counts from the request", func(t *testing.T) {
		h, _ := talk(t, func(m sim.Message) (sim.Message, time.Duration) {
			if _, ok := m.(Acquire); ok {
				return grant(m), 200 * ms
			}
			return nil, 0
		}, nil)
		if len(h) != 1 || h[0].Invoke.At != 200*ms || h[0].Return.At != Term {
			t.Errorf("history\n%v", h)
		}
	})
	t.Run("a grant that is too old is not used", func(t *testing.T) {
		h, _ := talk(t, func(m sim.Message) (sim.Message, time.Duration) {
			if _, ok := m.(Acquire); ok {
				return grant(m), Term
			}
			return nil, 0
		}, nil)
		if len(h) != 0 {
			t.Errorf("history\n%v", h)
		}
	})
	t.Run("numbers grow across a crash", func(t *testing.T) {
		_, got := talk(t, func(sim.Message) (sim.Message, time.Duration) { return nil, 0 }, func(s *sim.Sim) {
			s.At(1, "crash", func() { s.Crash(1); s.Restart(1) })
		})
		if len(got) != 2 || got[1].(Acquire).Seq <= got[0].(Acquire).Seq {
			t.Errorf("the service got %v", got)
		}
	})
}
