package sim_test

import (
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// echo returns every message to its sender.
type echo struct{}

func (echo) Start(sim.Context)                      {}
func (echo) Timer(sim.Context, sim.TimerID, string) {}
func (echo) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	ctx.Send(from, msg)
}

// caller greets node 0 once an hour, three times.
type caller struct{ calls int }

func (c *caller) Start(ctx sim.Context) { ctx.SetTimer(time.Hour, "call") }
func (c *caller) Timer(ctx sim.Context, _ sim.TimerID, _ string) {
	c.calls++
	ctx.Send(0, fmt.Sprintf("hello %d", c.calls))
	if c.calls < 3 {
		ctx.SetTimer(time.Hour, "call")
	}
}
func (c *caller) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	fmt.Printf("%v: %v says %q\n", ctx.Now().Round(time.Hour), from, msg)
}

func Example() {
	s, err := sim.New(sim.Config{Seed: 42})
	if err != nil {
		fmt.Println(err)
		return
	}
	s.AddNode("echo", func(sim.NodeID) sim.Node { return echo{} })
	s.AddNode("caller", func(sim.NodeID) sim.Node { return &caller{} })

	res := s.Run()
	fmt.Println("stopped:", res.Reason, "failure:", res.Failure)
	// Output:
	// 1h0m0s: n0 says "hello 1"
	// 2h0m0s: n0 says "hello 2"
	// 3h0m0s: n0 says "hello 3"
	// stopped: idle failure: <nil>
}
