package clock_test

import (
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
)

// lease prints when it thinks that ten seconds have passed.
type lease struct{}

func (lease) Start(ctx sim.Context)                          { ctx.SetTimer(10*time.Second, "expired") }
func (lease) Receive(sim.Context, sim.NodeID, sim.Message)   {}
func (lease) Timer(ctx sim.Context, _ sim.TimerID, _ string) { fmt.Println("expired at", ctx.Now()) }

// A slow clock makes a node hold on to its lease for too long.
func Example() {
	clocks, err := clock.New(clock.Config{})
	if err != nil {
		fmt.Println(err)
		return
	}
	s, err := sim.New(sim.Config{Clock: clocks})
	if err != nil {
		fmt.Println(err)
		return
	}
	id := s.AddNode("holder", func(sim.NodeID) sim.Node { return lease{} })
	c, _ := clock.Of(s)
	if _, err := c.Inject(clock.Fault{Name: "slow", Nodes: []sim.NodeID{id}, Drift: -200_000_000}); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println("the true time is", s.Run().Time)
	// Output:
	// expired at 10s
	// the true time is 12.5s
}
