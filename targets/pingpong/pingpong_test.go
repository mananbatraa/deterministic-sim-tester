package pingpong

import (
	"fmt"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// lossy drops and duplicates packets on top of a random latency.
type lossy struct {
	r         *rng.Rand
	drop, dup float64
}

func (l *lossy) Route(_ sim.Packet, buf []time.Duration) ([]time.Duration, string) {
	if l.r.Chance(l.drop) {
		return buf, "random loss"
	}
	buf = append(buf, l.r.Duration(time.Millisecond, 50*time.Millisecond))
	if l.r.Chance(l.dup) {
		buf = append(buf, l.r.Duration(time.Millisecond, 200*time.Millisecond))
	}
	return buf, ""
}

const pings = 40

// chaos sets up a client and a server on a bad network, with random crashes
// during the first ten seconds.
func chaos(s *sim.Sim) error {
	server := s.AddNode("server", func(sim.NodeID) sim.Node { return NewServer() })
	client := s.AddNode("client", func(sim.NodeID) sim.Node { return NewClient(server, pings, 100*time.Millisecond) })

	r := s.Rand("faults")
	for range 6 {
		victim := rng.Pick(r, []sim.NodeID{server, client})
		at := r.Duration(0, 5*time.Second)
		s.At(at, "crash", func() { s.Crash(victim) })
		s.At(at+r.Duration(0, time.Second), "restart", func() { s.Restart(victim) })
	}

	// The client never believes more than the server has made durable.
	s.AfterEvent("confirmed pings were counted", func() error {
		c, ok := s.Node(client).(*Client)
		if !ok {
			return nil
		}
		var counted uint64
		if b, ok := s.StableValue(server, seqKey); ok {
			for _, x := range b {
				counted = counted<<8 | uint64(x)
			}
		}
		if c.Acked() > counted {
			return fmt.Errorf("client has %d confirmations, server counted %d", c.Acked(), counted)
		}
		return nil
	})
	return nil
}

func chaosConfig(seed uint64) sim.Config {
	return sim.Config{
		Seed: seed, MaxTime: 10 * time.Minute,
		Network: func(r *rng.Rand) sim.Network { return &lossy{r: r, drop: 0.2, dup: 0.2} },
	}
}

func TestSurvivesChaos(t *testing.T) {
	for seed := range uint64(300) {
		s, err := sim.New(chaosConfig(seed))
		if err != nil {
			t.Fatal(err)
		}
		if err := chaos(s); err != nil {
			t.Fatal(err)
		}
		res := s.Run()
		if res.Failure != nil {
			t.Fatalf("seed %d: %v\n%s", seed, res.Failure, res.Failure.Stack)
		}
		if res.Reason != sim.StopIdle {
			t.Fatalf("seed %d: stopped by %v at %v", seed, res.Reason, res.Time)
		}
		if got := s.Node(1).(*Client).Acked(); got != pings {
			t.Fatalf("seed %d: %d of %d pings confirmed", seed, got, pings)
		}
		if got := s.Node(0).(*Server).Last(); got != pings {
			t.Fatalf("seed %d: server counted %d of %d", seed, got, pings)
		}
	}
}

func TestChaosIsDeterministic(t *testing.T) {
	seen := map[string]uint64{}
	for seed := range uint64(50) {
		res, err := sim.CheckDeterminism(chaosConfig(seed), chaos)
		if err != nil {
			t.Fatal(err)
		}
		h := res.Hash.String()
		if prev, dup := seen[h]; dup {
			t.Fatalf("seeds %d and %d produced the same execution", prev, seed)
		}
		seen[h] = seed
	}
}

const healed = 10 * time.Second

// swarm sets up a client and a server on a network that loses, repeats and
// reorders packets, and lets a random mix of faults loose on them until healed.
// After that every ping must get through.
func swarm(s *sim.Sim) error {
	server := s.AddNode("server", func(sim.NodeID) sim.Node { return NewServer() })
	client := s.AddNode("client", func(sim.NodeID) sim.Node { return NewClient(server, pings, 100*time.Millisecond) })
	if _, err := fault.Unleash(s, fault.Profile{End: healed}); err != nil {
		return err
	}
	checks := invariant.New(s)
	var counted invariant.Monotonic[sim.NodeID, uint64]
	checks.Always("the server never forgets a ping", func() error {
		if n, ok := s.Node(server).(*Server); ok {
			return counted.Observe(server, n.Last())
		}
		return nil
	})
	checks.Settles("every ping is confirmed", healed, time.Minute, func() error {
		c, okC := s.Node(client).(*Client)
		n, okS := s.Node(server).(*Server)
		if !okC || !okS || c.Acked() != pings || n.Last() != pings {
			return invariant.ErrNotYet
		}
		return nil
	})
	return nil
}

func swarmConfig(t *testing.T, seed uint64) sim.Config {
	t.Helper()
	network, err := net.New(net.Config{Default: net.Hostile()})
	if err != nil {
		t.Fatal(err)
	}
	clocks, err := clock.New(clock.Config{MaxDrift: 100 * clock.PPM})
	if err != nil {
		t.Fatal(err)
	}
	return sim.Config{Seed: seed, MaxTime: 10 * time.Minute, Network: network, Clock: clocks}
}

func TestSurvivesSwarm(t *testing.T) {
	var total net.LinkStats
	var crashes, pauses uint64
	rare := map[string]uint64{}
	for seed := range uint64(300) {
		s, err := sim.New(swarmConfig(t, seed))
		if err != nil {
			t.Fatal(err)
		}
		if err := swarm(s); err != nil {
			t.Fatal(err)
		}
		res := s.Run()
		if res.Failure != nil {
			t.Fatalf("seed %d: %v\n%s", seed, res.Failure, res.Failure.Stack)
		}
		if res.Reason != sim.StopIdle {
			t.Fatalf("seed %d: stopped by %v at %v", seed, res.Reason, res.Time)
		}
		n, _ := net.Of(s)
		st := n.Stats()
		total.Blocked += st.Blocked
		total.CutInFlight += st.CutInFlight
		total.Lost += st.Lost
		total.Duplicated += st.Duplicated
		total.Reordered += st.Reordered
		crashes += res.Stats.Crashes
		pauses += res.Stats.Pauses
		for _, p := range s.BuggifyPoints() {
			rare[p.Name] += p.Fired
		}
	}
	// A test that never hits its faults proves nothing.
	if total.Blocked == 0 || total.CutInFlight == 0 || total.Lost == 0 || total.Duplicated == 0 || total.Reordered == 0 {
		t.Errorf("some network fault never happened: %+v", total)
	}
	if crashes < 100 || pauses < 100 || len(rare) != 2 {
		t.Errorf("%d crashes, %d pauses, rare paths %v", crashes, pauses, rare)
	}
	for name, n := range rare {
		if n < 20 {
			t.Errorf("%s: taken %d times", name, n)
		}
	}
}

func TestSwarmIsDeterministic(t *testing.T) {
	seen := map[trace.Hash]bool{}
	for seed := range uint64(30) {
		res, err := sim.CheckDeterminism(swarmConfig(t, seed), swarm)
		if err != nil {
			t.Fatal(err)
		}
		seen[res.Hash] = true
	}
	if len(seen) != 30 {
		t.Errorf("30 seeds gave %d executions", len(seen))
	}
}

// forgetful is a Server that skips the write before confirming. The harness
// must notice, or the test above proves nothing.
type forgetful struct{ *Server }

func (f forgetful) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	if p, ok := msg.(Ping); ok && p.Seq == f.last+1 {
		f.last = p.Seq
		ctx.Send(from, Pong(p))
		return
	}
	f.Server.Receive(ctx, from, msg)
}

func TestCatchesMissingPersistence(t *testing.T) {
	s, err := sim.New(sim.Config{Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	server := s.AddNode("server", func(sim.NodeID) sim.Node { return forgetful{NewServer()} })
	s.AddNode("client", func(sim.NodeID) sim.Node { return NewClient(server, 100, 100*time.Millisecond) })
	s.At(200*time.Millisecond, "crash", func() { s.Crash(server) })
	s.At(300*time.Millisecond, "restart", func() { s.Restart(server) })
	res := s.Run()
	if res.Failure == nil || res.Failure.Kind != sim.FailAssertion || res.Failure.Node != server {
		t.Fatalf("failure = %v, want an assertion on the server", res.Failure)
	}
}

func TestRejectsForeignMessages(t *testing.T) {
	for _, to := range []sim.NodeID{0, 1} {
		s, err := sim.New(sim.Config{})
		if err != nil {
			t.Fatal(err)
		}
		s.AddNode("server", func(sim.NodeID) sim.Node { return NewServer() })
		s.AddNode("client", func(sim.NodeID) sim.Node { return NewClient(0, 1, time.Second) })
		s.Invoke(0, to, "garbage", func(ctx sim.Context, _ sim.Node) { ctx.Send(to, "garbage") })
		if res := s.Run(); res.Failure == nil || res.Failure.Kind != sim.FailAssertion {
			t.Errorf("node %v: failure = %v", to, res.Failure)
		}
	}
}
