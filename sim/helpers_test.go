package sim

import (
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// funcNode is a Node assembled from optional functions.
type funcNode struct {
	start   func(Context)
	receive func(Context, NodeID, Message)
	timer   func(Context, TimerID, string)
}

func (n *funcNode) Start(ctx Context) {
	if n.start != nil {
		n.start(ctx)
	}
}

func (n *funcNode) Receive(ctx Context, from NodeID, msg Message) {
	if n.receive != nil {
		n.receive(ctx, from, msg)
	}
}

func (n *funcNode) Timer(ctx Context, id TimerID, tag string) {
	if n.timer != nil {
		n.timer(ctx, id, tag)
	}
}

// always returns a Factory that hands out n at every boot.
func always(n *funcNode) Factory { return func(NodeID) Node { return n } }

func idle() Factory { return always(&funcNode{}) }

func newSim(t *testing.T, cfg Config) (*Sim, *trace.Recorder) {
	t.Helper()
	rec := &trace.Recorder{}
	cfg.Trace = rec
	s, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, rec
}

func mustPass(t *testing.T, res Result) {
	t.Helper()
	if res.Failure != nil {
		t.Fatalf("run failed: %v\n%s", res.Failure, res.Failure.Stack)
	}
}

func mustFail(t *testing.T, res Result, kind FailureKind) *Failure {
	t.Helper()
	if res.Failure == nil {
		t.Fatalf("run passed, want a %s failure", kind)
	}
	if res.Failure.Kind != kind {
		t.Fatalf("failure = %v, want kind %s", res.Failure, kind)
	}
	if res.Reason != StopFailed {
		t.Fatalf("reason = %v, want failed", res.Reason)
	}
	return res.Failure
}

func ofKind(rec *trace.Recorder, kind trace.Kind) []trace.Event {
	var out []trace.Event
	for _, e := range rec.Events {
		if e.Kind == kind {
			out = append(out, e)
		}
	}
	return out
}

// routeFunc adapts a function to a Network.
type routeFunc func(p Packet) ([]time.Duration, string)

func (f routeFunc) Route(p Packet, buf []time.Duration) ([]time.Duration, string) {
	d, reason := f(p)
	return append(buf, d...), reason
}

func fixedNet(f routeFunc) NetworkFactory { return func(*rng.Rand) Network { return f } }

func delay(ds ...time.Duration) NetworkFactory {
	return fixedNet(func(Packet) ([]time.Duration, string) { return ds, "" })
}
