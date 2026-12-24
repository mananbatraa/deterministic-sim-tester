package abd

import (
	"strconv"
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
	replicas = 3
	healed   = 10 * time.Second
	// The workload goes on for a while after healing. Packets that were sent
	// before keep their delay, which can be seconds on a throttled link.
	end = 20 * time.Second
)

// Target returns three replicas and three clients under random faults. Any number
// of replicas may be down at once: that costs answers, but never correctness.
func Target() target.Target {
	t := target.Target{
		Name:   "abd",
		About:  "a register on three replicas without a leader (Attiya, Bar-Noy, Dolev)",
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
	// Good enough for people, but not for deciding which of two writes was last.
	clocks, err := clock.New(clock.Config{MaxOffset: 250 * time.Millisecond, MaxDrift: 100 * clock.PPM})
	if err != nil {
		return sim.Config{}, err
	}
	return sim.Config{MaxTime: time.Minute, Network: network, Clock: clocks}, nil
}

func setup(bug Bug) target.Setup {
	return func(s *sim.Sim, gate *target.Gate) (target.Instance, error) {
		rec := history.NewRecorder(s.Now)
		checks := invariant.New(s)
		var servers, clients []sim.NodeID
		for i := range replicas {
			servers = append(servers, s.AddNode("replica-"+strconv.Itoa(i), func(sim.NodeID) sim.Node { return NewReplica(bug) }))
		}
		load := Workload{
			Keys: []string{"x"}, Think: 100 * time.Millisecond,
			Retry: 150 * time.Millisecond, Timeout: 500 * time.Millisecond, Until: end, Gate: gate,
		}
		for _, name := range []string{"ann", "bob", "cy"} {
			id := s.AddNode(name, func(sim.NodeID) sim.Node { return NewClient(bug, servers, load, rec) })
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
			Faults: fault.Profile{Nodes: servers, Clients: clients, End: healed},
			Checks: checks, Recorder: rec, Model: lincheck.Register(Initial),
			Counters: func() []target.Counter { return target.CountOps(rec) },
		}, nil
	}
}
