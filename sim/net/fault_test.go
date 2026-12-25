package net

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// reachable draws who gets a packet through to whom right now, in the format
// of matrix. It asks Route and checks that Connected agrees.
func reachable(t *testing.T, n *Network, nodes int) string {
	t.Helper()
	var cut []Link
	for from := range sim.NodeID(nodes) {
		for to := range sim.NodeID(nodes) {
			if from == to {
				continue
			}
			d, _ := n.Route(packet(from, to, 0), nil)
			if len(d) == 0 {
				cut = append(cut, Link{from, to})
			}
			if n.Connected(Link{from, to}) != (len(d) > 0) {
				t.Errorf("Connected(%v>%v) disagrees with Route", from, to)
			}
		}
	}
	return matrix(nodes, cut)
}

func TestOverlappingCuts(t *testing.T) {
	_, n, _ := build(t, 1, 4, Config{})
	const healthy = "-xxx x-xx xx-x xxx-"
	check := func(step, want string) {
		t.Helper()
		if got := reachable(t, n, 4); got != want {
			t.Errorf("%s:\ngot  %s\nwant %s", step, got, want)
		}
	}
	check("before", healthy)
	split := inject(t, n, Cut("split", Split(ids(0, 1), ids(2, 3))))
	check("split", "-x.. x-.. ..-x ..x-")
	lone := inject(t, n, Cut("lone", Isolate(0, ids(0, 1, 2, 3))))
	check("split and lone", "-... .-.. ..-x ..x-")
	if !n.Clear(split) {
		t.Error("Clear failed")
	}
	check("lone", "-... .-xx .x-x .xx-")
	everything := inject(t, n, Fault{Name: "blackout", Everywhere: true, Block: true})
	check("blackout", "-... .-.. ..-. ...-")
	if got := n.ActiveFaults(); !slices.Equal(got, []sim.FaultID{lone, everything}) {
		t.Errorf("active = %v", got)
	}
	if n.Clear(split) || n.Clear(0) {
		t.Error("cleared a fault that is not active")
	}
	if got := n.Heal(); got != 2 || len(n.ActiveFaults()) != 0 {
		t.Errorf("healed %d, active %v", got, n.ActiveFaults())
	}
	check("healed", healthy)
	if n.Heal() != 0 {
		t.Error("healed a healthy network")
	}
}

func TestFaultsAreTraced(t *testing.T) {
	_, n, rec := build(t, 1, 3, Config{})
	links := []Link{{2, 0}, {0, 1}, {2, 0}}
	a := inject(t, n, Fault{Name: "bad cable", Links: links, Loss: 0.25, Delay: 3 * ms})
	if links[0] != (Link{2, 0}) || links[1] != (Link{0, 1}) {
		t.Error("Inject reordered the caller's links")
	}
	b := inject(t, n, Fault{Everywhere: true, Block: true, SpareInFlight: true})
	n.Heal()
	want := []trace.Event{
		{Kind: trace.KindFaultStart, Ref: uint64(a), Name: "bad cable", Detail: "delay 3ms, loss 0.25: n0>n1 n2>n0"},
		{Kind: trace.KindFaultStart, Ref: uint64(b), Name: "network fault", Detail: "block new packets: all links"},
		{Kind: trace.KindFaultEnd, Ref: uint64(a), Name: "bad cable"},
		{Kind: trace.KindFaultEnd, Ref: uint64(b), Name: "network fault"},
	}
	for i := range want {
		want[i].Seq, want[i].Node, want[i].Peer = uint64(i+1), trace.NoNode, trace.NoNode
	}
	if !slices.Equal(rec.Events, want) {
		t.Errorf("trace:\n%v\nwant:\n%v", rec.Events, want)
	}
}

func TestFaultDescription(t *testing.T) {
	f := Fault{
		Links: []Link{{0, 1}}, Block: true, Delay: ms, Jitter: 2 * ms, Loss: 0.1, Duplicate: 0.2,
		Reorder: 0.3, ReorderDelay: 4 * ms, Bandwidth: 500,
	}
	want := "block, delay 1ms, jitter 2ms, loss 0.1, duplicate 0.2, reorder 0.3, reorder delay 4ms, bandwidth 500 B/s: n0>n1"
	if got := f.String(); got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
}

func TestInvalidFaults(t *testing.T) {
	_, n, rec := build(t, 1, 3, Config{})
	l := []Link{{0, 1}}
	for want, f := range map[string]Fault{
		"no links":      {Block: true},
		"both Links":    {Links: l, Everywhere: true, Block: true},
		"unknown node":  {Links: []Link{{0, 3}}, Block: true},
		"itself":        {Links: []Link{{1, 1}}, Block: true},
		"negative node": {Links: []Link{{-1, 1}}, Block: true},
		"no effect":     {Links: l},
		"Delay is":      {Links: l, Delay: -1},
		"Jitter":        {Links: l, Jitter: -1},
		"Loss":          {Links: l, Loss: math.NaN()},
		"Duplicate":     {Links: l, Duplicate: 2},
		"Reorder is":    {Links: l, Reorder: -2},
		"ReorderDelay":  {Links: l, ReorderDelay: -1},
		"Bandwidth":     {Links: l, Bandwidth: -1},
	} {
		if id, err := n.Inject(f); err == nil || id != 0 || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: id %d, err %v", want, id, err)
		}
	}
	if len(rec.Events) != 0 || len(n.ActiveFaults()) != 0 {
		t.Errorf("rejected faults left traces: %v", rec.Events)
	}
}

func TestEffectsAddUp(t *testing.T) {
	_, n, _ := build(t, 1, 2, Config{Default: LinkConfig{
		Latency: Latency{Base: 10, Jitter: 20}, Loss: 0.5, Duplicate: 0.1, Bandwidth: 1000,
	}})
	l := []Link{{0, 1}}
	inject(t, n, Fault{Links: l, Delay: 5, Jitter: 7, Loss: 0.5, Reorder: 0.25, ReorderDelay: 9, Bandwidth: 5000})
	slow := inject(t, n, Fault{Links: l, Delay: 1, Loss: 0.5, Duplicate: 0.5, ReorderDelay: 3, Bandwidth: 100})
	c := n.link(l[0]).cond
	want := LinkConfig{
		Latency: Latency{Base: 16, Jitter: 27}, Loss: 0.875, Duplicate: 0.55,
		Reorder: 0.25, ReorderDelay: 9, Bandwidth: 100,
	}
	if math.Abs(c.Duplicate-want.Duplicate) > 1e-12 {
		t.Errorf("duplicate %v", c.Duplicate)
	}
	c.Duplicate = want.Duplicate
	if c.LinkConfig != want || c.blocked != "" || c.cut != "" {
		t.Errorf("got  %+v\nwant %+v", c, want)
	}
	if other := n.link(Link{1, 0}).cond; other.Latency.Base != 10 || other.Bandwidth != 1000 {
		t.Errorf("the reverse link changed: %+v", other)
	}
	n.Clear(slow)
	if c := n.link(l[0]).cond; c.Loss != 0.75 || c.Duplicate != 0.1 || c.Bandwidth != 1000 {
		t.Errorf("after clearing: %+v", c)
	}
	n.Heal()
	if c := n.link(l[0]).cond; c.Latency.Base != 10 || c.Loss != 0.5 || c.Bandwidth != 1000 {
		t.Errorf("after healing: %+v", c)
	}
}

// inFlightRun has node 1 send to node 0 at the given times over a link that
// takes 10 ms, and returns what became of the packets.
func inFlightRun(t *testing.T, sendAt []time.Duration, faults func(s *sim.Sim, n *Network)) (*Network, []trace.Event) {
	t.Helper()
	s, n, rec := build(t, 1, 2, Config{Default: LinkConfig{Latency: Latency{Base: 10 * ms}}})
	for _, at := range sendAt {
		s.Invoke(at, 1, "send", func(ctx sim.Context, _ sim.Node) { ctx.Send(0, "x") })
	}
	faults(s, n)
	if res := s.Run(); res.Failure != nil {
		t.Fatal(res.Failure)
	}
	var out []trace.Event
	for _, e := range rec.Events {
		if e.Kind == trace.KindDeliver || e.Kind == trace.KindDrop {
			out = append(out, e)
		}
	}
	return n, out
}

func TestPacketsInFlightDuringACut(t *testing.T) {
	// Packet 1 lands before the cut, 2 during it, 3 is sent and lands during
	// it, 4 is sent during it and would land after it, 5 comes later.
	times := []time.Duration{0, 5 * ms, 13 * ms, 25 * ms, 31 * ms}
	for _, tt := range []struct {
		name  string
		spare bool
		links []Link
		want  []string // by packet
		stats LinkStats
	}{
		{
			"cut", false, []Link{{1, 0}},
			[]string{"", "cut in flight by c", "blocked by c", "blocked by c", ""},
			LinkStats{Packets: 5, Blocked: 2, CutInFlight: 1},
		},
		{
			"cut sparing packets in flight", true, []Link{{1, 0}},
			[]string{"", "", "blocked by c", "blocked by c", ""},
			LinkStats{Packets: 5, Blocked: 2},
		},
		{
			"cut in the other direction", false, []Link{{0, 1}},
			[]string{"", "", "", "", ""},
			LinkStats{Packets: 5},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			n, events := inFlightRun(t, times, func(s *sim.Sim, n *Network) {
				s.At(12*ms, "cut", func() {
					f := Cut("c", tt.links)
					f.SpareInFlight = tt.spare
					inject(t, n, f)
				})
				s.At(30*ms, "heal", func() { n.Heal() })
			})
			got := make([]string, len(times))
			for _, e := range events {
				got[e.Ref-1] = e.Detail
			}
			if len(events) != len(times) || !slices.Equal(got, tt.want) {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
			if st := n.LinkStats(Link{1, 0}); st != tt.stats {
				t.Errorf("stats = %+v", st)
			}
		})
	}
}

// A packet sent before a short cut and arriving after it was never touched by
// it.
func TestCutShorterThanTheLatency(t *testing.T) {
	_, events := inFlightRun(t, []time.Duration{0}, func(s *sim.Sim, n *Network) {
		s.At(3*ms, "cut", func() { inject(t, n, Cut("c", []Link{{1, 0}})) })
		s.At(6*ms, "heal", func() { n.Heal() })
	})
	if len(events) != 1 || events[0].Kind != trace.KindDeliver {
		t.Errorf("events = %v", events)
	}
}

func TestSpareAndHardCutTogether(t *testing.T) {
	_, events := inFlightRun(t, []time.Duration{0}, func(s *sim.Sim, n *Network) {
		s.At(2*ms, "cut", func() {
			soft := Cut("soft", []Link{{1, 0}})
			soft.SpareInFlight = true
			inject(t, n, soft)
			inject(t, n, Cut("hard", []Link{{1, 0}}))
		})
	})
	if len(events) != 1 || events[0].Detail != "cut in flight by hard" {
		t.Errorf("events = %v", events)
	}
}

// InForce shows the faults as they were injected, until they are cleared.
func TestInForce(t *testing.T) {
	_, n, _ := build(t, 1, 2, Config{})
	names := func() string {
		var all []string
		for _, f := range n.InForce() {
			all = append(all, f.Name)
		}
		return strings.Join(all, " ")
	}
	if got := names(); got != "" {
		t.Errorf("a new network has %q", got)
	}
	slow := inject(t, n, Fault{Name: "slow", Everywhere: true, Delay: time.Second})
	inject(t, n, Cut("cut", []Link{{0, 1}}))
	if got := names(); got != "slow cut" {
		t.Errorf("in force: %q", got)
	}
	if f := n.InForce()[0]; f.Delay != time.Second || !f.Everywhere {
		t.Errorf("the first one is %+v", f)
	}
	if !n.Clear(slow) {
		t.Error("Clear failed")
	}
	if got := names(); got != "cut" {
		t.Errorf("in force after one was cleared: %q", got)
	}
}
