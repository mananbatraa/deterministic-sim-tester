package net_test

import (
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
)

// beacon sends a number to node 1 every second.
type beacon struct{ n int }

func (b *beacon) Start(ctx sim.Context)                              { ctx.SetTimer(time.Second, "tick") }
func (b *beacon) Receive(_ sim.Context, _ sim.NodeID, _ sim.Message) {}
func (b *beacon) Timer(ctx sim.Context, _ sim.TimerID, _ string) {
	b.n++
	ctx.Send(1, b.n)
	if b.n < 5 {
		ctx.SetTimer(time.Second, "tick")
	}
}

// printer prints what it receives.
type printer struct{}

func (printer) Start(sim.Context) {}
func (printer) Receive(ctx sim.Context, _ sim.NodeID, msg sim.Message) {
	fmt.Println(ctx.Now(), "received", msg)
}
func (printer) Timer(sim.Context, sim.TimerID, string) {}

// A partition swallows what is sent while it lasts.
func Example() {
	link := net.LinkConfig{Latency: net.Latency{Base: 40 * time.Millisecond}}
	network, err := net.New(net.Config{Default: link})
	if err != nil {
		fmt.Println(err)
		return
	}
	s, err := sim.New(sim.Config{Seed: 1, Network: network})
	if err != nil {
		fmt.Println(err)
		return
	}
	a := s.AddNode("beacon", func(sim.NodeID) sim.Node { return &beacon{} })
	b := s.AddNode("printer", func(sim.NodeID) sim.Node { return printer{} })

	n, _ := net.Of(s)
	s.At(1500*time.Millisecond, "partition", func() {
		if _, err := n.Inject(net.Cut("split", net.Split([]sim.NodeID{a}, []sim.NodeID{b}))); err != nil {
			fmt.Println(err)
		}
	})
	s.At(3500*time.Millisecond, "heal", func() { n.Heal() })
	s.Run()
	fmt.Println(n.LinkStats(net.Link{From: a, To: b}).Blocked, "blocked")
	// Output:
	// 1.04s received 1
	// 4.04s received 4
	// 5.04s received 5
	// 2 blocked
}
