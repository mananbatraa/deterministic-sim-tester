package fault

import (
	"errors"
	"fmt"

	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
)

// Apply schedules the plan in a run. Call it once, after all nodes that the
// plan names have been added. It changes nothing if it returns an error.
//
// Every fault is traced from its start to its end, including crashes and
// pauses. Other code may crash and restart nodes too; at the end of a crash a
// node that is up already is left alone.
func (p Plan) Apply(s *sim.Sim) error {
	if err := p.Validate(len(s.Nodes())); err != nil {
		return err
	}
	x := &executor{s: s, plan: p.Clone()}
	x.net, _ = net.Of(s)
	x.clock, _ = clock.Of(s)
	x.disk, _ = disk.Of(s)
	var errs []error
	for i := range x.plan.Faults {
		if missing := x.missing(&x.plan.Faults[i]); missing != "" {
			errs = append(errs, fmt.Errorf("fault: entry %d (%s) needs a run with %s", i, x.plan.Faults[i].Name(), missing))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return err
	}
	if p.Buggify != nil {
		if err := s.EnableBuggify(*p.Buggify); err != nil {
			return err
		}
	}
	x.schedule()
	return nil
}

// executor carries out a plan.
type executor struct {
	s     *sim.Sim
	plan  Plan
	net   *net.Network
	clock *clock.Clocks
	disk  *disk.Disks

	active []func() // per fault: ends it, or nil if it is not in force
	down   []int    // per node: crashes, kills and shutdowns in force
	paused []int    // per node: pauses in force
}

// missing names the part that the run would need for a fault, or returns "".
func (x *executor) missing(f *Fault) string {
	switch {
	case f.Net != nil && x.net == nil:
		return "a sim/net network"
	case f.Clock != nil && x.clock == nil:
		return "sim/clock clocks"
	case (f.Disk != nil || f.Flip != nil) && x.disk == nil:
		return "sim/disk disks"
	}
	return ""
}

func (x *executor) schedule() {
	nodes := len(x.s.Nodes())
	x.active = make([]func(), len(x.plan.Faults))
	x.down, x.paused = make([]int, nodes), make([]int, nodes)
	for i := range x.plan.Faults {
		f := &x.plan.Faults[i]
		x.s.At(f.At, "begin "+f.Name(), func() { x.active[i] = x.begin(f) })
		if f.For > 0 {
			x.s.At(model.AddTime(f.At, f.For), "end "+f.Name(), func() { x.end(i) })
		}
	}
	if x.plan.Heal > 0 {
		x.s.At(x.plan.Heal, "heal", x.heal)
	}
}

// end ends a fault, if it is in force.
func (x *executor) end(i int) {
	if stop := x.active[i]; stop != nil {
		x.active[i] = nil
		stop()
	}
}

// begin starts a fault and returns the function that ends it, or nil if it is
// over at once.
func (x *executor) begin(f *Fault) func() {
	switch {
	case len(f.Crash) > 0:
		return x.hold(f, x.down, x.s.Crash, x.s.Restart)
	case len(f.Kill) > 0:
		return x.hold(f, x.down, x.s.Kill, x.s.Restart)
	case len(f.Stop) > 0:
		return x.hold(f, x.down, x.s.Terminate, func(n sim.NodeID) bool {
			x.s.Kill(n) // it had its time
			return x.s.Restart(n)
		})
	case len(f.Pause) > 0:
		return x.hold(f, x.paused, x.s.Pause, x.s.Resume)
	case f.Net != nil:
		id, err := x.net.Inject(*f.Net)
		x.must(err)
		return func() { x.net.Clear(id) }
	case f.Clock != nil:
		id, err := x.clock.Inject(*f.Clock)
		x.must(err)
		return func() { x.clock.Clear(id) }
	case f.Disk != nil:
		id, err := x.disk.Inject(*f.Disk)
		x.must(err)
		return func() { x.disk.Clear(id) }
	default:
		if err := x.disk.FlipBits(f.Flip.Node, f.Flip.File, f.Flip.Bits); err != nil {
			// There is no such file, or nothing in it, at this time.
			x.s.EndFault(x.s.BeginFault(nameFlip, "no effect: "+err.Error()))
		}
		return nil
	}
}

// must turns an error into a failure of the run. Validate has checked the plan
// and a run never loses nodes, so an error here is a bug of this package.
func (x *executor) must(err error) {
	if err != nil {
		panic(err)
	}
}

// hold stops nodes until every fault that wants them stopped has ended.
func (x *executor) hold(f *Fault, holds []int, stop, start func(sim.NodeID) bool) func() {
	nodes := f.processes()
	id := x.s.BeginFault(f.Name(), formatNodes(nodes))
	for _, n := range nodes {
		holds[n]++
		stop(n)
	}
	return func() {
		x.s.EndFault(id)
		for _, n := range nodes {
			if holds[n]--; holds[n] == 0 {
				start(n)
			}
		}
	}
}

func (x *executor) heal() {
	for i := range x.active {
		x.end(i)
	}
	// Faults that did not come from this plan end too.
	if x.net != nil {
		x.net.Heal()
	}
	if x.disk != nil {
		x.disk.Heal()
	}
	if x.clock != nil {
		x.clock.Heal()
		for _, id := range x.s.Nodes() {
			x.clock.Synchronize(id)
		}
	}
	x.s.DisableBuggify()
	for _, id := range x.s.Nodes() {
		x.s.Resume(id)
		x.s.Restart(id)
	}
}
