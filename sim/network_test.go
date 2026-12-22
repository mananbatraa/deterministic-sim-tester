package sim

import (
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// gate is a network with a fixed latency whose Admit and Attach are visible.
type gate struct {
	latency  time.Duration
	open     func(p Packet) (bool, string)
	asked    []Packet
	attached []*Sim
}

func (g *gate) Route(_ Packet, buf []time.Duration) ([]time.Duration, string) {
	return append(buf, g.latency), ""
}

func (g *gate) Admit(p Packet) (bool, string) {
	g.asked = append(g.asked, p)
	return g.open(p)
}

func (g *gate) Attach(s *Sim) { g.attached = append(g.attached, s) }

func open(Packet) (bool, string) { return true, "" }

func gateSim(t *testing.T, g *gate) (*Sim, *trace.Recorder) {
	t.Helper()
	return newSim(t, Config{Network: func(*rng.Rand) Network { return g }})
}

func TestAttachAndNetworkAccessor(t *testing.T) {
	g := &gate{open: open}
	s, _ := gateSim(t, g)
	if len(g.attached) != 1 || g.attached[0] != s {
		t.Fatalf("attached to %v", g.attached)
	}
	if s.Network() != Network(g) {
		t.Fatal("Network returned something else")
	}
}

func TestAdmitSeesThePacketAndCanDropIt(t *testing.T) {
	for _, tt := range []struct {
		name, reason, want string
	}{{"with reason", "cut", "cut"}, {"without reason", "", "lost"}} {
		t.Run(tt.name, func(t *testing.T) {
			g := &gate{latency: 5, open: func(Packet) (bool, string) { return false, tt.reason }}
			s, rec := gateSim(t, g)
			b := s.AddNode("b", always(&funcNode{receive: func(Context, NodeID, Message) { t.Error("delivered") }}))
			s.AddNode("a", idle())
			s.Invoke(3, 1, "send", func(ctx Context, _ Node) { ctx.Send(b, "hello") })
			res := s.Run()
			mustPass(t, res)
			if len(g.asked) != 1 {
				t.Fatalf("asked %d times", len(g.asked))
			}
			p := g.asked[0]
			if p.ID != 1 || p.SentAt != 3 || p.From != 1 || p.To != 0 || p.Msg != "hello" || p.Size < len("hello") {
				t.Errorf("packet = %+v", p)
			}
			drops := ofKind(rec, trace.KindDrop)
			if len(drops) != 1 || drops[0].Detail != tt.want || drops[0].At != 8 || drops[0].Peer != 1 || drops[0].Node != 0 {
				t.Errorf("drops = %v", drops)
			}
			if res.Stats.Dropped != 1 || res.Stats.Delivered != 0 {
				t.Errorf("stats = %+v", res.Stats)
			}
		})
	}
}

func TestMessageToSelfSkipsAdmit(t *testing.T) {
	g := &gate{open: func(Packet) (bool, string) { return false, "" }}
	s, _ := gateSim(t, g)
	got := 0
	s.AddNode("a", always(&funcNode{
		start:   func(ctx Context) { ctx.Send(0, "me") },
		receive: func(Context, NodeID, Message) { got++ },
	}))
	mustPass(t, s.Run())
	if got != 1 || len(g.asked) != 0 {
		t.Fatalf("received %d, network asked %d times", got, len(g.asked))
	}
}

// A packet that already reached a paused machine is no longer in the
// network's hands, even if the link is cut before the machine wakes up.
func TestAdmitIsAskedOnceForAPausedNode(t *testing.T) {
	cut := false
	g := &gate{latency: 10, open: func(Packet) (bool, string) { return !cut, "cut" }}
	s, _ := gateSim(t, g)
	got := 0
	s.AddNode("b", always(&funcNode{receive: func(Context, NodeID, Message) { got++ }}))
	s.AddNode("a", always(&funcNode{start: func(ctx Context) { ctx.Send(0, "x") }}))
	s.At(5, "pause", func() { s.Pause(0) })
	s.At(20, "cut", func() { cut = true })
	s.At(30, "resume", func() { s.Resume(0) })
	mustPass(t, s.Run())
	if got != 1 || len(g.asked) != 1 {
		t.Fatalf("received %d, network asked %d times", got, len(g.asked))
	}
}

func TestPacketSizeIsTheSameAtBothEnds(t *testing.T) {
	var sent []Packet
	g := &gate{open: open}
	s, _ := newSim(t, Config{Network: func(*rng.Rand) Network { return &sizeSpy{g, &sent} }})
	s.AddNode("b", idle())
	s.AddNode("a", always(&funcNode{start: func(ctx Context) {
		ctx.Send(0, []byte{})
		ctx.Send(0, make([]byte, 1000))
	}}))
	mustPass(t, s.Run())
	if len(sent) != 2 || len(g.asked) != 2 {
		t.Fatalf("sent %d, arrived %d", len(sent), len(g.asked))
	}
	if d := sent[1].Size - sent[0].Size; d < 1000 || d > 1010 {
		t.Errorf("1000 bytes added %d to the size", d)
	}
	for i := range sent {
		if sent[i].Size != g.asked[i].Size {
			t.Errorf("packet %d: size %d sent, %d on arrival", i, sent[i].Size, g.asked[i].Size)
		}
	}
}

type sizeSpy struct {
	*gate
	sent *[]Packet
}

func (s *sizeSpy) Route(p Packet, buf []time.Duration) ([]time.Duration, string) {
	*s.sent = append(*s.sent, p)
	return s.gate.Route(p, buf)
}

func TestFaultBookkeeping(t *testing.T) {
	s, rec := newSim(t, Config{})
	var a, b FaultID
	s.At(1, "", func() { a = s.BeginFault("cut", "n0>n1") })
	s.At(2, "", func() { b = s.BeginFault("slow", "") })
	s.At(3, "", func() {
		if !s.EndFault(a) || s.EndFault(a) || s.EndFault(0) || s.EndFault(99) {
			t.Error("EndFault does not track what is active")
		}
	})
	mustPass(t, s.Run())
	if a == 0 || b == 0 || a == b || s.ActiveFaults() != 1 {
		t.Fatalf("ids %d %d, %d active", a, b, s.ActiveFaults())
	}
	starts, ends := ofKind(rec, trace.KindFaultStart), ofKind(rec, trace.KindFaultEnd)
	if len(starts) != 2 || starts[0].Name != "cut" || starts[0].Detail != "n0>n1" || starts[0].Ref != uint64(a) || starts[0].Node != trace.NoNode {
		t.Errorf("starts = %v", starts)
	}
	if len(ends) != 1 || ends[0].Name != "cut" || ends[0].Ref != uint64(a) || ends[0].At != 3 {
		t.Errorf("ends = %v", ends)
	}
}
