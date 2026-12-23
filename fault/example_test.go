package fault_test

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/targets/pingpong"
)

// A plan can be written by hand or read from a file.
func ExamplePlan() {
	var plan fault.Plan
	err := json.Unmarshal([]byte(`{
		"heal": "10s",
		"faults": [
			{"at": "50ms", "for": "2s", "crash": [0]},
			{"at": "2500ms", "pause": [0, 1]}
		]
	}`), &plan)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(plan)

	s, err := sim.New(sim.Config{Seed: 1})
	if err != nil {
		fmt.Println(err)
		return
	}
	server := s.AddNode("server", func(sim.NodeID) sim.Node { return pingpong.NewServer() })
	s.AddNode("client", func(sim.NodeID) sim.Node { return pingpong.NewClient(server, 500, 100*time.Millisecond) })
	if err := plan.Apply(s); err != nil {
		fmt.Println(err)
		return
	}
	invariant.New(s).Eventually("all pings are counted", plan.Heal, time.Minute, func() error {
		if n, ok := s.Node(server).(*pingpong.Server); !ok || n.Last() < 500 {
			return invariant.ErrNotYet
		}
		return nil
	})
	fmt.Println("failure:", s.Run().Failure)
	// Output:
	// 50ms for 2s: crash (n0)
	// 2.5s to the end: pause (n0 n1)
	// 10s: heal
	// failure: <nil>
}

// A plan can be drawn from a seed. Every seed gets its own mix.
func ExampleGenerate() {
	plan, err := fault.Generate(8, fault.Profile{
		Nodes:     []sim.NodeID{0, 1, 2},
		End:       time.Minute,
		Kinds:     []fault.Kind{fault.Crash, fault.Partition, fault.ClockJump},
		MaxFaults: 2,
		MaxDown:   fault.Minority(3),
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(plan)
	// Output:
	// 3.113914236s for 28.873685134s: partition (block: n0>n2 n1>n2 n2>n0 n2>n1)
	// 7.699385123s for 8.218455623s: partition (block: n0>n2 n1>n2 n2>n0 n2>n1)
	// 13.344280307s for 4.057974918s: partition (block: n0>n1 n1>n0 n1>n2 n2>n1)
	// 18.793201448s for 11.270026257s: partition (block: n0>n2 n1>n2 n2>n0 n2>n1)
	// 40.896992629s for 3.999585097s: partition (block new packets: n0>n2 n1>n2 n2>n0 n2>n1)
	// 58.967874027s to the end: clock jump (jump -16.196581ms: n0)
	// 1m0s: heal
}
