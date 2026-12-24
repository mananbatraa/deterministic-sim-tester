package sim

import (
	"errors"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// closerNode counts how often each incarnation is closed.
type closerNode struct {
	funcNode
	closed int
	onStop func()
}

func (n *closerNode) Close() {
	n.closed++
	if n.onStop != nil {
		n.onStop()
	}
}

func TestEveryIncarnationIsClosedOnce(t *testing.T) {
	s, _ := newSim(t, Config{})
	var lives []*closerNode
	id := s.AddNode("a", func(NodeID) Node {
		lives = append(lives, &closerNode{})
		return lives[len(lives)-1]
	})
	s.At(1*time.Second, "crash", func() { s.Crash(id) })
	s.At(2*time.Second, "restart", func() { s.Restart(id) })
	s.At(3*time.Second, "kill", func() { s.Kill(id) })
	s.At(4*time.Second, "crash the machine, too", func() { s.Crash(id) })
	s.At(5*time.Second, "restart", func() { s.Restart(id) })
	mustPass(t, s.RunUntil(1500*time.Millisecond))
	if len(lives) != 1 || lives[0].closed != 1 {
		t.Fatalf("after the crash: %d lives", len(lives))
	}
	mustPass(t, s.RunUntil(10*time.Second))
	if len(lives) != 3 || lives[1].closed != 1 || lives[2].closed != 0 {
		t.Fatalf("before the end: %d lives", len(lives))
	}
	hash := s.Hash()
	s.Close()
	s.Close()
	for i, n := range lives {
		if n.closed != 1 {
			t.Errorf("life %d was closed %d times", i+1, n.closed)
		}
	}
	if s.Hash() != hash {
		t.Error("Close changed the hash")
	}
	if s.Node(id) != Node(lives[2]) {
		t.Error("the node is gone after Close")
	}
	if res := s.Run(); res.Reason != StopRequested {
		t.Errorf("a closed run ends with %v", res.Reason)
	}
}

func TestANodeThatCrashesItselfIsClosed(t *testing.T) {
	s, _ := newSim(t, Config{})
	n := &closerNode{}
	inCallback, closedInCallback := false, false
	n.onStop = func() { closedInCallback = inCallback }
	var id NodeID
	n.start = func(Context) {
		inCallback = true
		s.Crash(id)
		inCallback = false
	}
	id = s.AddNode("a", func(NodeID) Node { return n })
	mustPass(t, s.Run())
	if n.closed != 1 || !closedInCallback {
		t.Errorf("closed %d times, in the callback: %v", n.closed, closedInCallback)
	}
}

func TestANodeThatNeverStartedIsClosed(t *testing.T) {
	s, _ := newSim(t, Config{})
	n := &closerNode{}
	id := s.AddNode("a", func(id NodeID) Node {
		s.Crash(id)
		return n
	})
	mustPass(t, s.Run())
	s.Close()
	if n.closed != 1 || s.Status(id) != StatusDown {
		t.Errorf("closed %d times, node is %v", n.closed, s.Status(id))
	}
}

func TestCloseDuringARunIsMisuse(t *testing.T) {
	s, _ := newSim(t, Config{})
	s.At(0, "close", s.Close)
	_ = mustFail(t, s.Run(), FailMisuse)
}

func TestCheckDeterminismCloses(t *testing.T) {
	var all []*closerNode
	_, err := CheckDeterminism(Config{}, func(s *Sim) error {
		s.AddNode("a", func(NodeID) Node {
			all = append(all, &closerNode{})
			return all[len(all)-1]
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 || all[0].closed != 1 || all[1].closed != 1 {
		t.Errorf("%d nodes, not all closed", len(all))
	}
}

func TestDeviceFail(t *testing.T) {
	cause := errors.New("cause")
	s, rec := newSim(t, Config{})
	s.AddNode("other", idle())
	id := s.AddNode("a", always(&funcNode{start: func(ctx Context) {
		ctx.SetTimer(time.Second, "t")
	}, timer: func(ctx Context, _ TimerID, _ string) {
		DeviceOf(ctx).Fail(Failure{Kind: FailExit, Msg: "first", Err: cause, Stack: "s"})
		DeviceOf(ctx).Fail(Failure{Kind: FailDeadlock, Msg: "second"})
	}}))
	f := mustFail(t, s.Run(), FailExit)
	if f.Node != id || f.At != time.Second || f.Msg != "first" || f.Stack != "s" || !errors.Is(f, cause) {
		t.Errorf("failure = %+v", f)
	}
	if ev := ofKind(rec, trace.KindFailure); len(ev) != 1 || ev[0].Seq != f.Seq || ev[0].Name != "exit" {
		t.Errorf("events = %v", ev)
	}
}

func TestADeadNodeCannotFail(t *testing.T) {
	s, _ := newSim(t, Config{})
	var id NodeID
	id = s.AddNode("a", always(&funcNode{start: func(ctx Context) {
		s.Crash(id)
		DeviceOf(ctx).Fail(Failure{Kind: FailExit, Msg: "too late"})
	}}))
	mustPass(t, s.Run())
}

func TestDeviceOfAForeignContext(t *testing.T) {
	type wrapped struct{ Context }
	s, _ := newSim(t, Config{})
	s.AddNode("a", always(&funcNode{start: func(ctx Context) {
		if DeviceOf(wrapped{ctx}) != nil || DeviceOf(nil) != nil {
			ctx.Failf("a device out of nothing")
		}
		if d := DeviceOf(ctx); d == nil || d.Node() != ctx.ID() {
			ctx.Failf("no device")
		}
	}}))
	mustPass(t, s.Run())
}
