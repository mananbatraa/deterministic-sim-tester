package sim

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/canon"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

func TestConfigErrors(t *testing.T) {
	if _, err := New(Config{MaxTime: -1}); err == nil {
		t.Error("negative MaxTime accepted")
	}
	if _, err := New(Config{Network: func(*rng.Rand) Network { return nil }}); err == nil {
		t.Error("nil network accepted")
	}
}

func TestEmptyRunIsIdle(t *testing.T) {
	s, _ := newSim(t, Config{Seed: 9})
	res := s.Run()
	mustPass(t, res)
	if res.Reason != StopIdle || res.Time != 0 || res.Events != 0 || res.Seed != 9 {
		t.Fatalf("result = %+v", res)
	}
	if s.Step() {
		t.Fatal("Step found an event in an empty simulation")
	}
	if s.Err() != nil {
		t.Fatalf("Err = %v", s.Err())
	}
}

func TestTimeJumpsBetweenTimers(t *testing.T) {
	s, _ := newSim(t, Config{})
	var fired []string
	s.AddNode("a", always(&funcNode{
		start: func(ctx Context) {
			ctx.SetTimer(24*time.Hour, "day")
			ctx.SetTimer(time.Second, "second")
			ctx.SetTimer(-5, "negative")
			ctx.SetTimer(time.Second, "second again")
		},
		timer: func(ctx Context, _ TimerID, tag string) {
			fired = append(fired, fmt.Sprint(tag, " ", ctx.Now()))
		},
	}))
	res := s.Run()
	mustPass(t, res)
	want := []string{"negative 0s", "second 1s", "second again 1s", "day 24h0m0s"}
	if !slices.Equal(fired, want) {
		t.Fatalf("fired %q, want %q", fired, want)
	}
	if res.Time != 24*time.Hour {
		t.Fatalf("time = %v", res.Time)
	}
}

func TestCancelTimer(t *testing.T) {
	s, _ := newSim(t, Config{})
	var fired []string
	s.AddNode("a", always(&funcNode{
		start: func(ctx Context) {
			keep := ctx.SetTimer(time.Second, "keep")
			drop := ctx.SetTimer(time.Hour, "drop")
			if !ctx.CancelTimer(drop) {
				t.Error("armed timer not cancelled")
			}
			if ctx.CancelTimer(drop) {
				t.Error("timer cancelled twice")
			}
			if ctx.CancelTimer(0) || ctx.CancelTimer(keep+100) {
				t.Error("unknown timer cancelled")
			}
		},
		timer: func(ctx Context, id TimerID, tag string) {
			fired = append(fired, tag)
			if ctx.CancelTimer(id) {
				t.Error("fired timer cancelled")
			}
		},
	}))
	res := s.Run()
	mustPass(t, res)
	if !slices.Equal(fired, []string{"keep"}) {
		t.Fatalf("fired %q", fired)
	}
	// A cancelled timer must not drag the clock to the time it was set for.
	if res.Time != time.Second {
		t.Fatalf("time = %v, want 1s", res.Time)
	}
	if st := res.Stats; st.TimersSet != 2 || st.TimersFired != 1 || st.TimersCancelled != 1 {
		t.Fatalf("stats = %+v", st)
	}
}

func TestATimerMayCancelAnotherDueAtTheSameInstant(t *testing.T) {
	s, _ := newSim(t, Config{})
	var second TimerID
	fired := 0
	s.AddNode("a", always(&funcNode{
		start: func(ctx Context) {
			ctx.SetTimer(time.Second, "first")
			second = ctx.SetTimer(time.Second, "second")
		},
		timer: func(ctx Context, _ TimerID, _ string) {
			fired++
			if !ctx.CancelTimer(second) {
				t.Error("simultaneous timer could not be cancelled")
			}
		},
	}))
	mustPass(t, s.Run())
	if fired != 1 {
		t.Fatalf("%d timers fired, want 1", fired)
	}
}

func TestDelivery(t *testing.T) {
	type arrival struct {
		at  time.Duration
		msg Message
	}
	for _, tc := range []struct {
		name string
		net  NetworkFactory
		want []arrival
		stat Stats
	}{
		{"fixed delay", delay(5), []arrival{{5, "x"}}, Stats{Sent: 1, Delivered: 1}},
		{"negative delay", delay(-5), []arrival{{0, "x"}}, Stats{Sent: 1, Delivered: 1}},
		{"duplicates", delay(9, 3, 3), []arrival{{3, "x"}, {3, "x"}, {9, "x"}}, Stats{Sent: 1, Delivered: 3, Duplicated: 2}},
		{"loss", delay(), nil, Stats{Sent: 1, Dropped: 1}},
		{"huge delay saturates", delay(math.MaxInt64), []arrival{{math.MaxInt64, "x"}}, Stats{Sent: 1, Delivered: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _ := newSim(t, Config{Network: tc.net})
			var got []arrival
			b := s.AddNode("b", always(&funcNode{receive: func(ctx Context, from NodeID, msg Message) {
				if from != 1 {
					t.Errorf("from = %v", from)
				}
				got = append(got, arrival{ctx.Now(), msg})
			}}))
			s.AddNode("a", always(&funcNode{start: func(ctx Context) { ctx.Send(b, "x") }}))
			res := s.Run()
			mustPass(t, res)
			if !slices.Equal(got, tc.want) {
				t.Errorf("arrivals = %v, want %v", got, tc.want)
			}
			tc.stat.Boots = 2
			if res.Stats != tc.stat {
				t.Errorf("stats = %+v, want %+v", res.Stats, tc.stat)
			}
		})
	}
}

func TestDropReasonIsTraced(t *testing.T) {
	for reason, want := range map[string]string{"partition": "partition", "": "lost"} {
		s, rec := newSim(t, Config{Network: fixedNet(func(Packet) ([]time.Duration, string) { return nil, reason })})
		b := s.AddNode("b", idle())
		s.AddNode("a", always(&funcNode{start: func(ctx Context) { ctx.Send(b, "x") }}))
		mustPass(t, s.Run())
		drops := ofKind(rec, trace.KindDrop)
		if len(drops) != 1 || drops[0].Detail != want || drops[0].Node != 0 || drops[0].Peer != 1 {
			t.Errorf("drops = %v, want one with reason %q", drops, want)
		}
	}
}

func TestSelfSendSkipsTheNetwork(t *testing.T) {
	s, _ := newSim(t, Config{Network: delay()}) // loses everything
	inStart, received := false, false
	s.AddNode("a", always(&funcNode{
		start: func(ctx Context) {
			inStart = true
			ctx.Send(ctx.ID(), "note to self")
			inStart = false
		},
		receive: func(ctx Context, from NodeID, _ Message) {
			if inStart {
				t.Error("self-send re-entered the node")
			}
			received = from == ctx.ID() && ctx.Now() == 0
		},
	}))
	mustPass(t, s.Run())
	if !received {
		t.Fatal("self-send lost")
	}
}

func TestCrashLosesVolatileStateAndKeepsStable(t *testing.T) {
	s, _ := newSim(t, Config{})
	var log []string
	id := s.AddNode("a", func(NodeID) Node {
		ram := "" // rebuilt on every boot
		return &funcNode{
			start: func(ctx Context) {
				disk, ok := ctx.Stable().Get("k")
				log = append(log, fmt.Sprintf("boot %d ram=%q disk=%q,%v", ctx.Incarnation(), ram, disk, ok))
				ram = "set"
				ctx.Stable().Put("k", []byte("v"))
				ctx.SetTimer(10*time.Second, "never fires")
			},
			timer: func(ctx Context, _ TimerID, _ string) {
				log = append(log, fmt.Sprintf("timer in incarnation %d at %v", ctx.Incarnation(), ctx.Now()))
			},
		}
	})
	s.At(time.Second, "crash", func() {
		if !s.Crash(id) || s.Crash(id) {
			t.Error("Crash should succeed once")
		}
		if s.Status(id) != StatusDown || s.Node(id) != nil {
			t.Error("crashed node still up")
		}
		if v, ok := s.StableValue(id, "k"); !ok || string(v) != "v" {
			t.Error("stable storage unreadable while down")
		}
	})
	s.At(2*time.Second, "restart", func() {
		if !s.Restart(id) || s.Restart(id) {
			t.Error("Restart should succeed once")
		}
		if s.Status(id) != StatusBooting {
			t.Errorf("status = %v", s.Status(id))
		}
	})
	res := s.Run()
	mustPass(t, res)
	want := []string{
		`boot 1 ram="" disk="",false`,
		`boot 2 ram="" disk="v",true`,
		// Only the second incarnation's timer: 2s + 10s.
		`timer in incarnation 2 at 12s`,
	}
	if !slices.Equal(log, want) {
		t.Fatalf("log:\n%s\nwant:\n%s", strings.Join(log, "\n"), strings.Join(want, "\n"))
	}
	if res.Stats.Boots != 2 || res.Stats.Crashes != 1 {
		t.Fatalf("stats = %+v", res.Stats)
	}
}

func TestCrashCancelsPendingBoot(t *testing.T) {
	s, _ := newSim(t, Config{})
	id := s.AddNode("a", always(&funcNode{start: func(Context) { t.Error("node booted") }}))
	if !s.Crash(id) {
		t.Fatal("booting node could not be crashed")
	}
	res := s.Run()
	mustPass(t, res)
	if res.Events != 0 {
		t.Fatalf("%d events ran", res.Events)
	}
}

func TestMessagesAcrossACrash(t *testing.T) {
	// Sent at 0, arriving at 10, 20 and 30; the target is down during [15, 25).
	s, rec := newSim(t, Config{Network: delay(10, 20, 30)})
	var got []time.Duration
	b := s.AddNode("b", always(&funcNode{receive: func(ctx Context, _ NodeID, _ Message) { got = append(got, ctx.Now()) }}))
	a := s.AddNode("a", always(&funcNode{start: func(ctx Context) { ctx.Send(b, "x") }}))
	s.At(5, "sender dies", func() { s.Crash(a) })
	s.At(15, "crash", func() { s.Crash(b) })
	s.At(25, "restart", func() { s.Restart(b) })
	mustPass(t, s.Run())
	if !slices.Equal(got, []time.Duration{10, 30}) {
		t.Fatalf("delivered at %v, want [10 30]", got)
	}
	if d := ofKind(rec, trace.KindDrop); len(d) != 1 || d[0].Detail != "node is down" {
		t.Fatalf("drops = %v", d)
	}
}

func TestCrashInTheMiddleOfACallback(t *testing.T) {
	s, rec := newSim(t, Config{})
	b := s.AddNode("b", always(&funcNode{receive: func(_ Context, _ NodeID, msg Message) {
		if msg != "before" {
			t.Errorf("received %v from a dead node", msg)
		}
	}}))
	a := s.AddNode("a", always(&funcNode{start: func(ctx Context) {
		ctx.Send(b, "before")
		s.Crash(ctx.ID())
		ctx.Send(b, "after")
		ctx.Stable().Put("k", nil)
		ctx.Stable().Delete("k")
		ctx.Logf("ghost")
		ctx.Failf("ghost")
		ctx.Rand().Uint64()
		if ctx.SetTimer(1, "ghost") != 0 || ctx.CancelTimer(1) {
			t.Error("dead node has working timers")
		}
	}}))
	mustPass(t, s.Run())
	if _, ok := s.StableValue(a, "k"); ok {
		t.Error("dead node wrote stable storage")
	}
	if n := len(ofKind(rec, trace.KindSend)); n != 1 {
		t.Errorf("%d sends, want 1", n)
	}
}

func TestPauseHoldsEverythingInOrder(t *testing.T) {
	s, _ := newSim(t, Config{Network: delay(20)})
	var got []string
	note := func(ctx Context, what string) { got = append(got, fmt.Sprint(what, "@", int64(ctx.Now()))) }
	b := s.AddNode("b", always(&funcNode{
		start: func(ctx Context) {
			ctx.SetTimer(15, "t15")
			ctx.SetTimer(200, "t200")
		},
		receive: func(ctx Context, _ NodeID, msg Message) { note(ctx, msg.(string)) },
		timer:   func(ctx Context, _ TimerID, tag string) { note(ctx, tag) },
	}))
	s.AddNode("a", always(&funcNode{start: func(ctx Context) { ctx.Send(b, "m20") }}))
	s.Invoke(30, b, "call", func(ctx Context, _ Node) { note(ctx, "i30") })
	s.At(10, "pause", func() {
		if !s.Pause(b) || s.Pause(b) || !s.Paused(b) {
			t.Error("Pause should succeed once")
		}
	})
	s.At(100, "resume", func() {
		if !s.Resume(b) || s.Resume(b) || s.Paused(b) {
			t.Error("Resume should succeed once")
		}
	})
	res := s.Run()
	mustPass(t, res)
	if want := []string{"t15@100", "m20@100", "i30@100", "t200@200"}; !slices.Equal(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	if res.Stats.Pauses != 1 {
		t.Fatalf("stats = %+v", res.Stats)
	}
}

func TestBacklogTimerCanStillBeCancelled(t *testing.T) {
	s, _ := newSim(t, Config{})
	var second TimerID
	var fired []string
	a := s.AddNode("a", always(&funcNode{
		start: func(ctx Context) {
			ctx.SetTimer(10, "first")
			second = ctx.SetTimer(20, "second")
		},
		timer: func(ctx Context, _ TimerID, tag string) {
			fired = append(fired, tag)
			if !ctx.CancelTimer(second) {
				t.Error("overdue timer could not be cancelled")
			}
		},
	}))
	s.At(5, "pause", func() { s.Pause(a) })
	s.At(50, "resume", func() { s.Resume(a) })
	mustPass(t, s.Run())
	if !slices.Equal(fired, []string{"first"}) {
		t.Fatalf("fired %v", fired)
	}
}

func TestCrashWhilePaused(t *testing.T) {
	s, rec := newSim(t, Config{Network: delay(20)})
	b := s.AddNode("b", always(&funcNode{
		start:   func(ctx Context) { ctx.SetTimer(10, "held") },
		receive: func(Context, NodeID, Message) { t.Error("held message delivered after crash") },
		timer: func(ctx Context, _ TimerID, _ string) {
			if ctx.Incarnation() == 1 {
				t.Error("held timer fired after crash")
			}
		},
	}))
	s.AddNode("a", always(&funcNode{start: func(ctx Context) { ctx.Send(b, "x") }}))
	s.At(5, "pause", func() { s.Pause(b) })
	s.At(30, "crash", func() { s.Crash(b) })
	s.At(40, "restart", func() {
		s.Restart(b)
		if s.Paused(b) || s.Resume(b) {
			t.Error("restarted node still paused")
		}
	})
	res := s.Run()
	mustPass(t, res)
	if d := ofKind(rec, trace.KindDrop); len(d) != 1 || res.Stats.Dropped != 1 {
		t.Fatalf("drops = %v, stats = %+v", d, res.Stats)
	}
}

func TestInvoke(t *testing.T) {
	s, rec := newSim(t, Config{})
	a := s.AddNode("a", idle())
	calls := 0
	call := func(ctx Context, n Node) {
		calls++
		if ctx.ID() != a || n != s.Node(a) {
			t.Error("wrong node")
		}
		ctx.Logf("hello from %v", ctx.ID())
	}
	s.Invoke(5, a, "op", call)
	s.At(10, "crash", func() { s.Crash(a) })
	s.Invoke(20, a, "op", call)
	mustPass(t, s.Run())
	if calls != 1 {
		t.Fatalf("%d calls ran, want 1", calls)
	}
	if l := ofKind(rec, trace.KindLog); len(l) != 1 || l[0].Detail != "hello from n0" {
		t.Fatalf("log = %v", l)
	}
	if d := ofKind(rec, trace.KindDrop); len(d) != 1 || d[0].Name != "op" {
		t.Fatalf("drops = %v", d)
	}
}

func TestSchedulingInThePastRunsNow(t *testing.T) {
	s, _ := newSim(t, Config{})
	var at []time.Duration
	s.At(100, "outer", func() {
		s.At(50, "late", func() { at = append(at, s.Now()) })
		s.At(math.MinInt64, "very late", func() { at = append(at, s.Now()) })
	})
	mustPass(t, s.Run())
	if !slices.Equal(at, []time.Duration{100, 100}) {
		t.Fatalf("ran at %v", at)
	}
}

func TestStable(t *testing.T) {
	s, rec := newSim(t, Config{})
	id := s.AddNode("a", always(&funcNode{start: func(ctx Context) {
		st := ctx.Stable()
		buf := []byte("one")
		st.Put("b", buf)
		buf[0] = 'X' // the store must have copied
		st.Put("a", nil)
		st.Put("c", []byte("three"))
		if v, ok := st.Get("b"); !ok || string(v) != "one" {
			t.Errorf("b = %q, %v", v, ok)
		} else {
			v[0] = 'Y' // and must hand out copies
		}
		if v, _ := st.Get("b"); string(v) != "one" {
			t.Errorf("stored value changed to %q", v)
		}
		if v, ok := st.Get("a"); !ok || v == nil || len(v) != 0 {
			t.Errorf("empty value = %v, %v", v, ok)
		}
		if k := st.Keys(); !slices.Equal(k, []string{"a", "b", "c"}) {
			t.Errorf("keys = %v", k)
		}
		if !st.Delete("b") || st.Delete("b") {
			t.Error("Delete should succeed once")
		}
		if _, ok := st.Get("b"); ok {
			t.Error("deleted key still present")
		}
		st.Put("c", []byte("3"))
	}}))
	mustPass(t, s.Run())
	if v, _ := s.StableValue(id, "c"); string(v) != "3" {
		t.Errorf("c = %q", v)
	}
	if n := len(ofKind(rec, trace.KindPersist)); n != 5 {
		t.Errorf("%d persist events, want 5", n)
	}
}

func TestFailures(t *testing.T) {
	boom := errors.New("boom")
	node := func(start func(Context)) func(*Sim) {
		return func(s *Sim) { s.AddNode("a", always(&funcNode{start: start})) }
	}
	for _, tc := range []struct {
		name  string
		setup func(*Sim)
		kind  FailureKind
		msg   string
	}{
		{"assertion", node(func(ctx Context) { ctx.Failf("bad %d", 7) }), FailAssertion, "bad 7"},
		{"node panic", node(func(Context) { panic("oops") }), FailPanic, "oops"},
		{"runtime panic", node(func(Context) { _ = []int{}[len("x")] }), FailPanic, "index out of range"},
		{"control panic", func(s *Sim) { s.At(0, "x", func() { panic(boom) }) }, FailPanic, "boom"},
		{"factory panic", func(s *Sim) { s.AddNode("a", func(NodeID) Node { panic("ctor") }) }, FailPanic, "ctor"},
		{"nil factory", func(s *Sim) { s.AddNode("a", nil) }, FailMisuse, "nil factory"},
		{"nil node", func(s *Sim) { s.AddNode("a", func(NodeID) Node { return nil }) }, FailMisuse, "returned nil"},
		{"unknown target", node(func(ctx Context) { ctx.Send(5, "x") }), FailMisuse, "unknown node 5"},
		{"negative target", node(func(ctx Context) { ctx.Send(-1, "x") }), FailMisuse, "unknown node -1"},
		{"nil message", node(func(ctx Context) { ctx.Send(0, nil) }), FailMisuse, "nil message"},
		{"unencodable message", node(func(ctx Context) { ctx.Send(0, func() {}) }), FailMisuse, "canonical"},
		{"crash unknown", func(s *Sim) { s.Crash(3) }, FailMisuse, "Crash: unknown node 3"},
		{"restart unknown", func(s *Sim) { s.Restart(3) }, FailMisuse, "Restart"},
		{"pause unknown", func(s *Sim) { s.Pause(3) }, FailMisuse, "Pause"},
		{"resume unknown", func(s *Sim) { s.Resume(3) }, FailMisuse, "Resume"},
		{"invoke unknown", func(s *Sim) { s.Invoke(0, 3, "x", func(Context, Node) {}) }, FailMisuse, "Invoke"},
		{"nil invoke", func(s *Sim) { s.Invoke(0, s.AddNode("a", idle()), "x", nil) }, FailMisuse, "nil function"},
		{"nil control", func(s *Sim) { s.At(0, "x", nil) }, FailMisuse, "nil function"},
		{"nil check", func(s *Sim) { s.AfterEvent("x", nil) }, FailMisuse, "nil function"},
		{"nested run", func(s *Sim) { s.At(0, "x", func() { s.Run() }) }, FailMisuse, "inside an event"},
		{"nested step", func(s *Sim) { s.At(0, "x", func() { s.Step() }) }, FailMisuse, "inside an event"},
		{"invariant", func(s *Sim) {
			s.At(0, "x", func() {})
			s.AfterEvent("never", func() error { return boom })
		}, FailInvariant, "never: boom"},
		{"invariant panic", func(s *Sim) {
			s.At(0, "x", func() {})
			s.AfterEvent("never", func() error { panic(boom) })
		}, FailPanic, "boom"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, rec := newSim(t, Config{})
			tc.setup(s)
			f := mustFail(t, s.Run(), tc.kind)
			if !strings.Contains(f.Msg, tc.msg) {
				t.Errorf("message %q does not contain %q", f.Msg, tc.msg)
			}
			if err := s.Err(); !errors.Is(err, f) || !strings.Contains(err.Error(), tc.msg) {
				t.Errorf("Err = %v", err)
			}
			if (f.Stack != "") != (tc.kind == FailPanic) {
				t.Errorf("stack present = %v for kind %s", f.Stack != "", f.Kind)
			}
			ev := ofKind(rec, trace.KindFailure)
			if len(ev) != 1 || ev[0].Seq != f.Seq || ev[0].Name != string(tc.kind) {
				t.Errorf("failure events = %v, failure = %+v", ev, f)
			}
			if s.Step() || s.Run().Reason != StopFailed {
				t.Error("a failed run continued")
			}
		})
	}
}

func TestFailureUnwraps(t *testing.T) {
	s, _ := newSim(t, Config{})
	s.AddNode("a", always(&funcNode{start: func(ctx Context) { ctx.Send(0, make(chan int)) }}))
	if f := mustFail(t, s.Run(), FailMisuse); !errors.Is(f, canon.ErrUnsupported) {
		t.Fatalf("failure does not wrap the cause: %v", f)
	}
}

func TestOnlyTheFirstFailureCounts(t *testing.T) {
	s, rec := newSim(t, Config{})
	s.AddNode("a", always(&funcNode{start: func(ctx Context) {
		ctx.Failf("first")
		ctx.Failf("second")
		panic("third")
	}}))
	if f := mustFail(t, s.Run(), FailAssertion); f.Msg != "first" {
		t.Fatalf("failure = %v", f)
	}
	if n := len(ofKind(rec, trace.KindFailure)); n != 1 {
		t.Fatalf("%d failure events", n)
	}
}

func TestContextDoesNotOutliveItsCallback(t *testing.T) {
	for name, use := range map[string]func(Context){
		"Send":          func(c Context) { c.Send(0, "x") },
		"SetTimer":      func(c Context) { c.SetTimer(1, "x") },
		"CancelTimer":   func(c Context) { c.CancelTimer(1) },
		"Rand":          func(c Context) { c.Rand() },
		"Logf":          func(c Context) { c.Logf("x") },
		"Failf":         func(c Context) { c.Failf("x") },
		"Stable.Put":    func(c Context) { c.Stable().Put("k", nil) },
		"Stable.Delete": func(c Context) { c.Stable().Delete("k") },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newSim(t, Config{})
			var leaked Context
			s.AddNode("a", always(&funcNode{start: func(ctx Context) { leaked = ctx }}))
			// Another node's callback is no better than no callback at all.
			s.AddNode("b", always(&funcNode{start: func(Context) { use(leaked) }}))
			f := mustFail(t, s.Run(), FailMisuse)
			if !strings.HasPrefix(f.Msg, name+" called outside") {
				t.Fatalf("message = %q", f.Msg)
			}
		})
	}
}

func TestContextLeakedToTheHarness(t *testing.T) {
	for name, use := range map[string]func(*Sim, func()){
		"scheduled action": func(s *Sim, leak func()) { s.At(1, "leak", leak) },
		"check":            func(s *Sim, leak func()) { s.AfterEvent("leak", func() error { leak(); return nil }) },
		"between runs":     func(s *Sim, leak func()) { s.Run(); leak() },
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := newSim(t, Config{})
			var leaked Context
			s.AddNode("a", always(&funcNode{start: func(ctx Context) { leaked = ctx }}))
			use(s, func() { leaked.Send(0, "x") })
			_ = mustFail(t, s.Run(), FailMisuse)
		})
	}
}

func TestDelaysSaturateLateInARun(t *testing.T) {
	s, _ := newSim(t, Config{})
	fired := time.Duration(0)
	s.AddNode("a", always(&funcNode{
		start: func(ctx Context) { ctx.SetTimer(time.Hour, "first") },
		timer: func(ctx Context, _ TimerID, tag string) {
			fired = ctx.Now()
			if tag == "first" {
				ctx.SetTimer(math.MaxInt64, "end of time")
			}
		},
	}))
	mustPass(t, s.Run())
	if fired != math.MaxInt64 {
		t.Fatalf("last timer fired at %v", fired)
	}
}

func TestMutationInFlightIsCaught(t *testing.T) {
	type batch struct{ Entries []int }
	setup := func(s *Sim) {
		b := s.AddNode("b", idle())
		s.AddNode("a", always(&funcNode{start: func(ctx Context) {
			entries := []int{1, 2, 3}
			ctx.Send(b, batch{entries})
			entries[0] = 99 // the classic aliasing bug
		}}))
	}
	s, _ := newSim(t, Config{})
	setup(s)
	if f := mustFail(t, s.Run(), FailMutation); f.Node != 0 || !strings.Contains(f.Msg, "sim.batch") {
		t.Fatalf("failure = %v", f)
	}

	s, _ = newSim(t, Config{SkipMutationCheck: true})
	setup(s)
	mustPass(t, s.Run())
}

func TestReceiverMutatingASharedBroadcastIsCaught(t *testing.T) {
	s, _ := newSim(t, Config{})
	grab := func(_ Context, _ NodeID, msg Message) { msg.([]int)[0]++ }
	s.AddNode("b", always(&funcNode{receive: grab}))
	s.AddNode("c", always(&funcNode{receive: grab}))
	s.AddNode("a", always(&funcNode{start: func(ctx Context) {
		shared := []int{1}
		ctx.Send(0, shared)
		ctx.Send(1, shared)
	}}))
	_ = mustFail(t, s.Run(), FailMutation)
}

// metronome reschedules itself every period, forever.
func metronome(period time.Duration) Factory {
	return always(&funcNode{
		start: func(ctx Context) { ctx.SetTimer(period, "tick") },
		timer: func(ctx Context, _ TimerID, _ string) { ctx.SetTimer(period, "tick") },
	})
}

func TestBudgets(t *testing.T) {
	t.Run("max time", func(t *testing.T) {
		s, _ := newSim(t, Config{MaxTime: 95})
		s.AddNode("a", metronome(10))
		res := s.Run()
		mustPass(t, res)
		if res.Reason != StopMaxTime || res.Time != 95 || res.Stats.TimersFired != 9 {
			t.Fatalf("result = %+v", res)
		}
		if again := s.Run(); again != res {
			t.Fatalf("a finished run moved: %+v", again)
		}
	})
	t.Run("event exactly at max time runs", func(t *testing.T) {
		s, _ := newSim(t, Config{MaxTime: 90})
		s.AddNode("a", metronome(10))
		if res := s.Run(); res.Reason != StopMaxTime || res.Stats.TimersFired != 9 {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("idle before max time", func(t *testing.T) {
		s, _ := newSim(t, Config{MaxTime: 90})
		s.AddNode("a", idle())
		if res := s.Run(); res.Reason != StopIdle || res.Time != 0 {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("max events", func(t *testing.T) {
		s, _ := newSim(t, Config{MaxEvents: 7})
		s.AddNode("a", metronome(10))
		res := s.Run()
		mustPass(t, res)
		if res.Reason != StopMaxEvents || res.Events != 7 || s.Step() {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("livelock", func(t *testing.T) {
		s, _ := newSim(t, Config{MaxEventsPerInstant: 50})
		s.AddNode("a", metronome(0))
		_ = mustFail(t, s.Run(), FailLivelock)
	})
	t.Run("busy but advancing is not livelock", func(t *testing.T) {
		s, _ := newSim(t, Config{MaxEventsPerInstant: 2, MaxEvents: 1000})
		s.AddNode("a", metronome(1))
		if res := s.Run(); res.Reason != StopMaxEvents {
			t.Fatalf("result = %+v", res)
		}
	})
	t.Run("stop", func(t *testing.T) {
		s, _ := newSim(t, Config{})
		s.AddNode("a", metronome(10))
		s.At(35, "stop", s.Stop)
		if res := s.Run(); res.Reason != StopRequested || res.Time != 35 {
			t.Fatalf("result = %+v", res)
		}
	})
}

func TestRunUntil(t *testing.T) {
	s, _ := newSim(t, Config{MaxTime: 100})
	s.AddNode("a", metronome(10))
	for _, tc := range []struct {
		run    func() Result
		at     time.Duration
		fired  uint64
		reason StopReason
	}{
		{func() Result { return s.RunUntil(25) }, 25, 2, StopDeadline},
		{func() Result { return s.RunUntil(10) }, 25, 2, StopDeadline}, // never backwards
		{func() Result { return s.RunFor(5) }, 30, 3, StopDeadline},
		{func() Result { return s.RunFor(-5) }, 30, 3, StopDeadline},
		{func() Result { return s.RunFor(math.MaxInt64) }, 100, 10, StopMaxTime},
	} {
		res := tc.run()
		if res.Time != tc.at || res.Stats.TimersFired != tc.fired || res.Reason != tc.reason {
			t.Fatalf("result = %+v, want time %v, %d fired, %v", res, tc.at, tc.fired, tc.reason)
		}
	}

	quiet, _ := newSim(t, Config{MaxTime: 100})
	if res := quiet.RunUntil(40); res.Time != 40 || res.Reason != StopDeadline {
		t.Fatalf("idle RunUntil: %+v", res)
	}
	if res := quiet.RunUntil(400); res.Time != 100 || res.Reason != StopMaxTime {
		t.Fatalf("idle RunUntil past MaxTime: %+v", res)
	}
}

// Driving a run in pieces must not change it.
func TestSteppingEqualsRunning(t *testing.T) {
	whole := chaosRun(t, 3, nil)
	for name, drive := range map[string]func(*Sim){
		"step": func(s *Sim) {
			for s.Step() {
			}
		},
		"slices": func(s *Sim) {
			for s.RunFor(7*time.Millisecond).Reason == StopDeadline {
			}
		},
	} {
		if got := chaosRun(t, 3, drive); got.Hash != whole.Hash || got.Reason != whole.Reason {
			t.Errorf("%s: %+v, want %+v", name, got, whole)
		}
	}
}

func TestLateNodesAndLookups(t *testing.T) {
	s, _ := newSim(t, Config{})
	s.AddNode("first", idle())
	s.At(50, "join", func() {
		s.AddNode("second", always(&funcNode{start: func(ctx Context) {
			if ctx.Now() != 50 || !slices.Equal(ctx.Nodes(), []NodeID{0, 1}) {
				t.Errorf("late node sees now=%v nodes=%v", ctx.Now(), ctx.Nodes())
			}
		}}))
	})
	mustPass(t, s.Run())
	if s.Name(1) != "second" || s.Status(1) != StatusUp {
		t.Errorf("late node: %q %v", s.Name(1), s.Status(1))
	}
	if s.Name(9) != "" || s.Status(9) != StatusDown || s.Node(9) != nil || s.Paused(9) {
		t.Error("unknown node has state")
	}
	if _, ok := s.StableValue(9, "k"); ok {
		t.Error("unknown node has storage")
	}
}

func TestStrings(t *testing.T) {
	for got, want := range map[string]string{
		StatusDown.String(): "down", StatusBooting.String(): "booting", StatusUp.String(): "up",
		Status(9).String(): "status(9)", StopIdle.String(): "idle", StopFailed.String(): "failed",
		StopReason(99).String(): "reason(99)", NodeID(3).String(): "n3",
	} {
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
}
