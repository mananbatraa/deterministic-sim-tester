package register

import (
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/lincheck"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

const (
	healed = 10 * time.Second
	// end is when the clients stop. A burst of loss in net.Hostile lasts for a number of packets, and a client that gets no
	// answer sends only seven in a second. With 5 s, one of 7,000 seeds had a burst that was longer.
	end = 20 * time.Second
)

// Target returns a server and three clients under random faults.
func Target() target.Target {
	t := target.Target{
		Name:   "register",
		About:  "one server with named registers, judged by its clients",
		Config: config,
		Setup:  setup(None),
		Limits: true,
	}
	for _, b := range Bugs() {
		t.Bugs = append(t.Bugs, target.Bug{Name: b.String(), About: b.About(), Setup: setup(b)})
	}
	return t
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
	return sim.Config{MaxTime: time.Minute, Network: network, Clock: clocks}, nil
}

func setup(bug Bug) target.Setup {
	return func(s *sim.Sim, gate *target.Gate) (target.Instance, error) {
		rec := history.NewRecorder(s.Now)
		checks := invariant.New(s)
		server := s.AddNode("server", func(sim.NodeID) sim.Node { return NewServer(bug) })
		load := Workload{
			Keys: []string{"x", "y"}, Think: 100 * time.Millisecond,
			Retry: 150 * time.Millisecond, Timeout: time.Second, Until: end, Gate: gate,
		}
		var clients []sim.NodeID
		for _, name := range []string{"ann", "bob", "cy"} {
			id := s.AddNode(name, func(sim.NodeID) sim.Node { return NewClient(bug, server, load, rec) })
			clients = append(clients, id)
			if gate.Limited() {
				continue // it may have nothing to do after healing
			}
			checks.Progress(name+" gets answers after healing", healed, end-healed, func() int {
				if c, ok := s.Node(id).(*Client); ok {
					return c.Answered()
				}
				return 0
			})
		}
		s.At(end+5*time.Second, "done", s.Stop)
		return target.Instance{
			Faults: fault.Profile{Clients: clients, End: healed},
			Checks: checks, Recorder: rec, Model: lincheck.Register(Initial),
			Counters: func() []target.Counter { return target.CountOps(rec) },
		}, nil
	}
}
