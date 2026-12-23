package clock

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// Fault disturbs the clocks of some nodes for a while. The effects of several
// faults add up.
type Fault struct {
	// Name appears in the trace. Empty means "clock fault".
	Name string
	// Nodes are the nodes concerned.
	Nodes []sim.NodeID
	// Everywhere applies the fault to all nodes, including those added later.
	// Nodes must then be empty.
	Everywhere bool

	// Jump moves the wall clock, forward or back. It jumps by the same amount
	// in the other direction when the fault is cleared.
	Jump time.Duration
	// Drift makes both clocks run faster, or slower if negative. What the
	// clocks gained or lost remains when the fault is cleared;
	// [Clocks.Synchronize] corrects the wall clock.
	Drift PPB
}

// Validate checks the fault for a run with the given number of nodes. Inject
// does so too.
func (f *Fault) Validate(nodes int) error {
	var errs []error
	switch {
	case f.Everywhere && len(f.Nodes) > 0:
		errs = append(errs, errors.New("both Nodes and Everywhere are set"))
	case !f.Everywhere && len(f.Nodes) == 0:
		errs = append(errs, errors.New("no nodes given"))
	}
	for _, id := range f.Nodes {
		if id < 0 || int(id) >= nodes {
			errs = append(errs, fmt.Errorf("unknown node %v, there are %d", id, nodes))
		}
	}
	if f.Jump == 0 && f.Drift == 0 {
		errs = append(errs, errors.New("the fault has no effect"))
	}
	errs = append(errs, validOffset("Jump", f.Jump), f.Drift.validate("Drift"))
	return errors.Join(errs...)
}

// String describes the effects and the nodes.
func (f Fault) String() string {
	var parts []string
	if f.Jump != 0 {
		sign := ""
		if f.Jump > 0 {
			sign = "+"
		}
		parts = append(parts, fmt.Sprintf("jump %s%v", sign, f.Jump))
	}
	if f.Drift != 0 {
		parts = append(parts, fmt.Sprintf("drift %v", f.Drift))
	}
	where := "all nodes"
	if !f.Everywhere {
		names := make([]string, len(f.Nodes))
		for i, id := range f.Nodes {
			names[i] = id.String()
		}
		where = strings.Join(names, " ")
	}
	return strings.Join(parts, ", ") + ": " + where
}

func (f *Fault) covers(id sim.NodeID) bool {
	return f.Everywhere || slices.Contains(f.Nodes, id)
}

type activeFault struct {
	id sim.FaultID
	Fault
}

// Inject adds a fault and traces it. The fault lasts until Clear is called
// with the ID that Inject returns.
func (c *Clocks) Inject(f Fault) (sim.FaultID, error) {
	if f.Name == "" {
		f.Name = "clock fault"
	}
	if err := f.Validate(len(c.sim.Nodes())); err != nil {
		return 0, fmt.Errorf("clock: fault %q: %w", f.Name, err)
	}
	f.Nodes = slices.Clone(f.Nodes)
	slices.Sort(f.Nodes)
	f.Nodes = slices.Compact(f.Nodes)
	id := c.sim.BeginFault(f.Name, f.String())
	c.settle()
	c.faults = append(c.faults, activeFault{id, f})
	c.update(&f)
	return id, nil
}

// Clear removes a fault and traces it. It reports false if there is no such
// clock fault.
func (c *Clocks) Clear(id sim.FaultID) bool {
	for i := range c.faults {
		if c.faults[i].id == id {
			c.settle()
			f := c.faults[i].Fault
			c.faults = slices.Delete(c.faults, i, i+1)
			c.update(&f)
			c.sim.EndFault(id)
			return true
		}
	}
	return false
}

// Heal removes every fault, oldest first, and returns how many there were.
// The clocks keep what drift they accumulated.
func (c *Clocks) Heal() int {
	count := len(c.faults)
	for len(c.faults) > 0 {
		c.Clear(c.faults[0].id)
	}
	return count
}

// ActiveFaults returns the IDs of the faults in force, oldest first.
func (c *Clocks) ActiveFaults() []sim.FaultID {
	ids := make([]sim.FaultID, len(c.faults))
	for i := range c.faults {
		ids[i] = c.faults[i].id
	}
	return ids
}

// settle makes sure that every node has a clock before the faults change:
// one created afterwards would not know what happened before.
func (c *Clocks) settle() {
	for _, id := range c.sim.Nodes() {
		c.node(id)
	}
}

// update applies a change of fault f to the clocks it covers.
func (c *Clocks) update(f *Fault) {
	for i, k := range c.nodes {
		if k != nil && f.covers(sim.NodeID(i)) {
			c.apply(sim.NodeID(i), k)
		}
	}
}
