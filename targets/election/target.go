package election

import (
	"fmt"
	"strconv"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

const (
	nodes  = 5
	healed = 10 * time.Second
	end    = 20 * time.Second
)

// Target returns five nodes that elect leaders under random faults. No term may
// have two leaders, no node may go back to an earlier term, and once the faults
// have healed all nodes must agree on a leader.
func Target() target.Target {
	t := target.Target{
		Name:   "election",
		About:  "five nodes elect a leader for each term, as in Raft",
		Config: config,
		Setup:  setup(None),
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
	clocks, err := clock.New(clock.NTP())
	if err != nil {
		return sim.Config{}, err
	}
	return sim.Config{MaxTime: time.Minute, Network: network, Clock: clocks}, nil
}

func setup(bug Bug) target.Setup {
	return func(s *sim.Sim, _ *target.Gate) (target.Instance, error) {
		for i := range nodes {
			s.AddNode("node-"+strconv.Itoa(i), func(sim.NodeID) sim.Node { return NewNode(bug) })
		}
		var leaders invariant.Fixed[uint64, sim.NodeID]
		var terms invariant.Monotonic[sim.NodeID, uint64]
		checks := invariant.New(s)
		each := func(do func(id sim.NodeID, n *Node) error) error {
			for _, id := range s.Nodes() {
				if n, ok := s.Node(id).(*Node); ok {
					if err := do(id, n); err != nil {
						return err
					}
				}
			}
			return nil
		}
		checks.Always("one leader per term", func() error {
			return each(func(id sim.NodeID, n *Node) error {
				if n.Role() != Leader {
					return nil
				}
				if err := leaders.Observe(n.Term(), id); err != nil {
					return fmt.Errorf("the leader of term %w", err)
				}
				return nil
			})
		})
		checks.Always("terms never go back", func() error {
			return each(func(id sim.NodeID, n *Node) error { return terms.Observe(id, n.Term()) })
		})
		checks.Eventually("all agree on a leader after healing", healed, end-healed, func() error {
			agree := 0
			var first *Node
			err := each(func(id sim.NodeID, n *Node) error {
				if first == nil {
					first = n
				}
				if n.Leader() < 0 || n.Leader() != first.Leader() || n.Term() != first.Term() {
					return fmt.Errorf("%v is in term %d with leader %v", id, n.Term(), n.Leader())
				}
				agree++
				return nil
			})
			if err == nil && agree < nodes {
				return invariant.ErrNotYet
			}
			return err
		})
		s.At(end+time.Second, "done", s.Stop)
		return target.Instance{
			Faults: fault.Profile{End: healed, MaxFaults: 12},
			Checks: checks,
			Counters: func() []target.Counter {
				last := uint64(0)
				_ = each(func(_ sim.NodeID, n *Node) error { last = max(last, n.Term()); return nil })
				return []target.Counter{{Name: "terms", Value: int(last)}, {Name: "terms with a leader", Value: leaders.Len()}}
			},
		}, nil
	}
}
