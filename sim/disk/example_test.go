package disk_test

import (
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
)

// notes writes two lines to a file but syncs only the first.
type notes struct{}

func (notes) Start(ctx sim.Context) {
	d := ctx.Disk()
	if old, err := d.ReadFile("notes"); err == nil {
		fmt.Printf("after the crash: %q\n", old)
		return
	}
	if err := d.Create("notes"); err != nil {
		fmt.Println(err)
		return
	}
	if _, err := d.Append("notes", []byte("synced\n")); err != nil {
		fmt.Println(err)
		return
	}
	d.Sync("notes", func(ctx sim.Context, err error) {
		fmt.Println("content synced:", err)
		ctx.Disk().SyncDir(func(ctx sim.Context, err error) {
			fmt.Println("name synced:", err)
			if _, err := ctx.Disk().Append("notes", []byte("not synced\n")); err != nil {
				fmt.Println(err)
			}
		})
	})
}
func (notes) Receive(sim.Context, sim.NodeID, sim.Message) {}
func (notes) Timer(sim.Context, sim.TimerID, string)       {}

// A power failure takes what was not synced.
func Example() {
	config := disk.SSD()
	config.Crash = disk.CrashLoseAll // the default decides at random
	disks, err := disk.New(config)
	if err != nil {
		fmt.Println(err)
		return
	}
	s, err := sim.New(sim.Config{Seed: 1, Disk: disks})
	if err != nil {
		fmt.Println(err)
		return
	}
	s.AddNode("notes", func(sim.NodeID) sim.Node { return notes{} })
	s.At(time.Second, "power failure", func() { s.Crash(0); s.Restart(0) })
	s.Run()
	// Output:
	// content synced: <nil>
	// name synced: <nil>
	// after the crash: "synced\n"
}
