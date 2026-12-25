package sim

import (
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// polite is a node that wants to be asked before it ends, or says that it does not.
type polite struct {
	funcNode
	terminate func(Context) bool
}

func (n *polite) Terminate(ctx Context) bool { return n.terminate(ctx) }

func TestTerminate(t *testing.T) {
	asked := 0
	handler := func(handled bool) Factory {
		return func(NodeID) Node { return &polite{terminate: func(Context) bool { asked++; return handled }} }
	}
	for _, tt := range []struct {
		name  string
		node  Factory
		asked int
		after Status
	}{
		{"no handler", idle(), 0, StatusDown},
		{"a handler", handler(true), 1, StatusUp},
		{"a handler that does not want it", handler(false), 1, StatusDown},
	} {
		t.Run(tt.name, func(t *testing.T) {
			asked = 0
			s, rec := newSim(t, Config{})
			id := s.AddNode("a", tt.node)
			accepted := false
			s.At(time.Second, "stop", func() { accepted = s.Terminate(id) })
			mustPass(t, s.RunUntil(2*time.Second))
			if !accepted || asked != tt.asked || s.Status(id) != tt.after {
				t.Errorf("accepted %v, asked %d times, node is %v", accepted, asked, s.Status(id))
			}
			calls := ofKind(rec, trace.KindInvoke)
			if len(calls) != 1 || calls[0].Name != "terminate" || calls[0].At != time.Second {
				t.Errorf("in the trace: %v", calls)
			}
			crashes := ofKind(rec, trace.KindCrash)
			if (len(crashes) == 1) != (tt.after == StatusDown) || len(crashes) == 1 && crashes[0].Detail != "killed" {
				t.Errorf("crashes: %v", crashes)
			}
		})
	}
}

func TestTerminateANodeThatIsDownOrStarting(t *testing.T) {
	s, _ := newSim(t, Config{})
	var order []string
	id := s.AddNode("a", func(NodeID) Node {
		n := &polite{terminate: func(Context) bool { order = append(order, "asked"); return true }}
		n.start = func(Context) { order = append(order, "started") }
		return n
	})
	s.At(time.Second, "crash", func() {
		s.Crash(id)
		if s.Terminate(id) {
			t.Error("a node that is down accepted the request")
		}
	})
	s.At(2*time.Second, "restart", func() {
		s.Restart(id)
		if !s.Terminate(id) {
			t.Error("a node that boots did not accept the request")
		}
	})
	mustPass(t, s.Run())
	if len(order) != 3 || order[1] != "started" || order[2] != "asked" {
		t.Errorf("order %q", order)
	}
	s.Terminate(7)
	_ = mustFail(t, s.Run(), FailMisuse)
}
