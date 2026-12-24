// Package pool tests an ordinary Go program on the wasm engine: guests/pool, a pool of
// connections that goroutines share. The program was not written for the simulator and
// checks itself with a panic, as a stress test would. What the simulator adds is
// that every run is different and can be repeated, and that an hour of it takes seconds.
//
// The planted bugs are of the kind that needs two things to happen in the same
// instant, or in an unusual order.
package pool

import (
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/guests"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/wasm"
)

const (
	healed = 2 * time.Second
	work   = "2s" // how long the program works after each start
)

// bugs are the planted mistakes. The program knows them by the same names.
var bugs = []target.Bug{
	{Name: "late-count", About: "a connection counts only once it is open, so too many are opened at the same time"},
	{Name: "ghost-waiter", About: "who gives up waiting stays in line, and gets a connection that nobody returns"},
	{Name: "lost-grant", About: "a connection that is handed over in the instant of the timeout is lost"},
	{Name: "failed-dial", About: "a dial that fails uses up a place in the pool for good"},
	{Name: "quiet-discard", About: "a broken connection makes room, but those who wait are not told"},
}

// Target returns the program with crashes, pauses and wrong clocks.
func Target() target.Target {
	t := target.Target{
		Name:   "pool",
		About:  "real Go code on the wasm engine: goroutines that share a pool of connections",
		Config: config,
		Setup:  setup(""),
	}
	for _, b := range bugs {
		b.Setup = setup(b.Name)
		t.Bugs = append(t.Bugs, b)
	}
	return t
}

func config() (sim.Config, error) {
	clocks, err := clock.New(clock.Config{MaxDrift: 100 * clock.PPM})
	if err != nil {
		return sim.Config{}, err
	}
	return sim.Config{MaxTime: 5 * time.Minute, Clock: clocks}, nil
}

func setup(bug string) target.Setup {
	return func(s *sim.Sim, _ *target.Gate) (target.Instance, error) {
		module, err := guests.Load("pool")
		if err != nil {
			return target.Instance{}, err
		}
		program, err := wasm.New(wasm.Config{Module: module, Args: []string{"pool", "-for", work, "-bug", bug}})
		if err != nil {
			return target.Instance{}, err
		}
		id := s.AddNode("pool", program)
		checks := invariant.New(s)
		checks.Settles("the program finishes", healed, 2*time.Minute, func() error {
			if g, ok := s.Node(id).(*wasm.Guest); ok {
				if _, exited := g.Exited(); exited {
					return nil
				}
			}
			return invariant.ErrNotYet
		})
		return target.Instance{
			Faults: fault.Profile{End: healed, MaxFaults: 3},
			Checks: checks,
			Counters: func() []target.Counter {
				var calls int
				if g, ok := s.Node(id).(*wasm.Guest); ok {
					calls = int(g.Calls())
				}
				return []target.Counter{{Name: "host calls of the last life", Value: calls}}
			},
		}, nil
	}
}
