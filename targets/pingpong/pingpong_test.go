package pingpong

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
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

// partitioned repeats chaos on a simulated network that also loses, repeats
// and reorders packets, with the client and the server cut off from each other
// now and then, in one direction or both.
func partitioned(s *sim.Sim) error {
	if err := chaos(s); err != nil {
		return err
	}
	n, ok := net.Of(s)
	if !ok {
		return errors.New("not running on a simulated network")
	}
	r := s.Rand("partitions")
	shapes := [][]net.Link{{{From: 0, To: 1}}, {{From: 1, To: 0}}, net.Split([]sim.NodeID{0}, []sim.NodeID{1})}
	for range 5 {
		links := rng.Pick(r, shapes)
		lasts := r.Duration(0, 2*time.Second)
		s.At(r.Duration(0, 5*time.Second), "partition", func() {
			id, err := n.Inject(net.Cut("partition", links))
			if err != nil {
				panic(err)
			}
			s.At(s.Now()+lasts, "heal", func() { n.Clear(id) })
		})
	}
	return nil
}

func TestSurvivesPartitions(t *testing.T) {
	network, err := net.New(net.Config{Default: net.Hostile()})
	if err != nil {
		t.Fatal(err)
	}
	var total net.LinkStats
	for seed := range uint64(300) {
		s, err := sim.New(sim.Config{Seed: seed, MaxTime: 10 * time.Minute, Network: network})
		if err != nil {
			t.Fatal(err)
		}
		if err := partitioned(s); err != nil {
			t.Fatal(err)
		}
		res := s.Run()
		if res.Failure != nil {
			t.Fatalf("seed %d: %v\n%s", seed, res.Failure, res.Failure.Stack)
		}
		if res.Reason != sim.StopIdle || s.Node(1).(*Client).Acked() != pings || s.Node(0).(*Server).Last() != pings {
			t.Fatalf("seed %d: not finished, stopped by %v at %v", seed, res.Reason, res.Time)
		}
		n, _ := net.Of(s)
		st := n.Stats()
		total.Blocked += st.Blocked
		total.CutInFlight += st.CutInFlight
		total.Lost += st.Lost
		total.Duplicated += st.Duplicated
		total.Reordered += st.Reordered
	}
	// A test that never hits its faults proves nothing.
	if total.Blocked == 0 || total.CutInFlight == 0 || total.Lost == 0 || total.Duplicated == 0 || total.Reordered == 0 {
		t.Errorf("some fault never happened: %+v", total)
	}
	if _, err := sim.CheckDeterminism(sim.Config{Seed: 7, Network: network}, partitioned); err != nil {
		t.Error(err)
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
