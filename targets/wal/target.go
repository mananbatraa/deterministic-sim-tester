package wal

import (
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

const (
	ms     = time.Millisecond
	healed = 2 * time.Second // the end of all faults
	// The end of the workload. Syncs that began before healing keep their delay
	// and queue behind each other, so recovery can take seconds.
	runEnd = 12 * time.Second
)

// Target returns a log to which values of random sizes are appended while faults
// hit the disk and the node. When they are over the log must take values again.
// The run ends with one more power failure, after which everything acknowledged
// must be there.
func Target() target.Target {
	t := target.Target{
		Name:   "wal",
		About:  "a write-ahead log on a disk that tears, fails and fills up",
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
	disks, err := disk.New(disk.HDD())
	return sim.Config{Disk: disks}, err
}

func setup(bug Bug) target.Setup {
	return func(s *sim.Sim, gate *target.Gate) (target.Instance, error) {
		check := NewChecker(s, 0)
		id := s.AddNode("log", func(sim.NodeID) sim.Node { return New(bug, check) })

		load := s.Rand("load")
		for at := time.Duration(0); at < runEnd; {
			value := make([]byte, load.Intn(1500))
			for i := range value {
				value[i] = byte(load.Uint64())
			}
			if at >= gate.Wait() && gate.Next() == target.Go {
				s.Invoke(at, id, "append", func(ctx sim.Context, n sim.Node) { n.(*Log).Append(ctx, value) })
			}
			gap := 40 * ms
			if at > healed {
				gap = time.Second
			}
			at += load.Duration(0, gap)
		}

		checks := invariant.New(s)
		if !gate.Limited() {
			checks.Progress("the log works after healing", healed, runEnd-healed, func() int { return check.Stats().Acked })
		}
		s.At(runEnd+healed, "final crash", func() { s.Crash(id); s.Restart(id) })
		return target.Instance{
			// Kinds that damage data silently are left out unless someone asks for
			// them: a single copy cannot survive them.
			Faults: fault.Profile{End: healed, MaxDamaged: 1},
			Checks: checks,
			Counters: func() []target.Counter {
				st := check.Stats()
				return []target.Counter{
					{Name: "values acknowledged", Value: st.Acked},
					{Name: "recoveries", Value: st.Recoveries},
					{Name: "fatal errors", Value: st.Fatals},
				}
			},
		}, nil
	}
}
