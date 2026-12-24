package pingpong

import (
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

const (
	pings  = 40
	healed = 10 * time.Second
)

// Target returns a client and a server on a network that loses, repeats and
// reorders packets, with random faults on top. Once they heal, every ping must
// get through.
func Target() target.Target {
	return target.Target{
		Name:   "pingpong",
		About:  "tutorial: pings that are counted exactly once",
		Config: config,
		Setup:  setup,
	}
}

func config() (sim.Config, error) {
	network, err := net.New(net.Config{Default: net.Hostile()})
	if err != nil {
		return sim.Config{}, err
	}
	clocks, err := clock.New(clock.Config{MaxDrift: 100 * clock.PPM})
	if err != nil {
		return sim.Config{}, err
	}
	return sim.Config{MaxTime: 10 * time.Minute, Network: network, Clock: clocks}, nil
}

func setup(s *sim.Sim, _ *target.Gate) (target.Instance, error) {
	server := s.AddNode("server", func(sim.NodeID) sim.Node { return NewServer() })
	client := s.AddNode("client", func(sim.NodeID) sim.Node { return NewClient(server, pings, 100*time.Millisecond) })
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
	return target.Instance{Faults: fault.Profile{End: healed}, Checks: checks}, nil
}
