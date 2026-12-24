package lease

import (
	"fmt"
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
	healed = 15 * time.Second
	end    = 30 * time.Second
)

// Target returns a lock service, a storage and three clients under random faults.
// Unlike in the other targets the clients suffer like everyone else, because a client
// that is frozen while it holds a lease is what leases are worst at.
func Target() target.Target {
	t := target.Target{
		Name:   "lease",
		About:  "a file guarded by a lock with leases and fencing tokens",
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
	clocks, err := clock.New(clock.NTP())
	if err != nil {
		return sim.Config{}, err
	}
	return sim.Config{MaxTime: time.Minute, Network: network, Clock: clocks}, nil
}

func setup(bug Bug) target.Setup {
	return func(s *sim.Sim, gate *target.Gate) (target.Instance, error) {
		rec := history.NewRecorder(s.Now)
		checks := invariant.New(s)
		locker := s.AddNode("locker", func(sim.NodeID) sim.Node { return NewLocker(bug) })
		storage := s.AddNode("storage", func(sim.NodeID) sim.Node { return NewStorage(bug) })

		type lease struct {
			client sim.NodeID
			seq    uint64
		}
		var tokens invariant.Fixed[uint64, lease]
		var tokenErr error
		updates, refused := 0, 0
		watch := Watch{
			Granted: func(client sim.NodeID, g Grant) {
				if err := tokens.Observe(g.Token, lease{client, g.Seq}); err != nil && tokenErr == nil {
					tokenErr = fmt.Errorf("the lease with token %w", err)
				}
			},
			Updated: func() { updates++ },
			Refused: func() { refused++ },
		}
		checks.Always("every token belongs to one lease", func() error { return tokenErr })

		load := Workload{Pause: 100 * time.Millisecond, Work: 250 * time.Millisecond, Retry: 100 * time.Millisecond, Until: end, Gate: gate}
		for _, name := range []string{"ann", "bob", "cy"} {
			s.AddNode(name, func(sim.NodeID) sim.Node { return NewClient(locker, storage, load, rec, watch) })
		}
		// Whose turn it is depends on luck: the lock has no queue, so nobody is promised
		// to get it in time. But somebody has to.
		if !gate.Limited() {
			checks.Progress("updates go on after healing", healed, end-healed, func() int { return updates })
		}
		s.At(end+5*time.Second, "done", s.Stop)
		return target.Instance{
			Faults: fault.Profile{End: healed, MaxFaults: 12},
			Checks: checks, Recorder: rec, Model: lincheck.Register(Initial),
			Counters: func() []target.Counter {
				return append(target.CountOps(rec),
					target.Counter{Name: "leases", Value: tokens.Len()}, target.Counter{Name: "updates", Value: updates},
					target.Counter{Name: "requests refused", Value: refused})
			},
		}, nil
	}
}
