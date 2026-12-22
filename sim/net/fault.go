package net

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// Fault makes some links worse for a while. Its effects add to the links'
// normal behaviour and to those of other faults: delays add up, a packet
// survives only if it survives every source of loss, and the smallest
// bandwidth counts.
type Fault struct {
	// Name appears in the trace and in drop reasons. Empty means "network
	// fault".
	Name string
	// Links are the links concerned. [Split], [OneWay], [Isolate], [Bridge]
	// and [Ring] build common shapes.
	Links []Link
	// Everywhere applies the fault to all links, including those of nodes
	// added later. Links must then be empty.
	Everywhere bool

	// Block cuts the links. Packets sent while the fault lasts are lost, and
	// so are packets that would arrive while it lasts.
	Block bool
	// SpareInFlight lets packets that were on their way when Block began
	// arrive all the same.
	SpareInFlight bool
	// Delay is added to the latency of every packet.
	Delay time.Duration
	// Jitter widens the uniform part of the latency.
	Jitter time.Duration
	// Loss, Duplicate and Reorder are additional probabilities; see
	// LinkConfig.
	Loss, Duplicate, Reorder float64
	// ReorderDelay raises the longest hold-up of reordered packets.
	ReorderDelay time.Duration
	// Bandwidth caps the bytes per second. Zero means no cap.
	Bandwidth int64
}

// Cut returns a fault that blocks links in the direction they point.
func Cut(name string, links []Link) Fault { return Fault{Name: name, Links: links, Block: true} }

func (f *Fault) validate(nodes int) error {
	var linkErr error
	if f.Everywhere {
		if len(f.Links) > 0 {
			linkErr = errors.New("both Links and Everywhere are set")
		}
	} else {
		linkErr = validateLinks(f.Links)
		for _, l := range f.Links {
			if linkErr == nil && int(max(l.From, l.To)) >= nodes {
				linkErr = fmt.Errorf("link %v names an unknown node, there are %d", l, nodes)
			}
		}
	}
	err := errors.Join(
		linkErr,
		notNegative("Delay", f.Delay),
		notNegative("Jitter", f.Jitter),
		probability("Loss", f.Loss),
		probability("Duplicate", f.Duplicate),
		probability("Reorder", f.Reorder),
		notNegative("ReorderDelay", f.ReorderDelay),
		notNegative("Bandwidth", f.Bandwidth),
	)
	if err == nil && f.effects() == "" {
		err = errors.New("the fault has no effect")
	}
	return err
}

// effects describes what the fault does, or returns "" if it does nothing.
func (f *Fault) effects() string {
	var parts []string
	add := func(on bool, format string, args ...any) {
		if on {
			parts = append(parts, fmt.Sprintf(format, args...))
		}
	}
	add(f.Block && !f.SpareInFlight, "block")
	add(f.Block && f.SpareInFlight, "block new packets")
	add(f.Delay > 0, "delay %v", f.Delay)
	add(f.Jitter > 0, "jitter %v", f.Jitter)
	add(f.Loss > 0, "loss %v", f.Loss)
	add(f.Duplicate > 0, "duplicate %v", f.Duplicate)
	add(f.Reorder > 0, "reorder %v", f.Reorder)
	add(f.ReorderDelay > 0, "reorder delay %v", f.ReorderDelay)
	add(f.Bandwidth > 0, "bandwidth %d B/s", f.Bandwidth)
	return strings.Join(parts, ", ")
}

// String describes the effects and the links.
func (f Fault) String() string {
	where := "all links"
	if !f.Everywhere {
		where = formatLinks(f.Links)
	}
	return f.effects() + ": " + where
}

// applyTo worsens the state of a link.
func (f *Fault) applyTo(c *condition) {
	if f.Block {
		if c.blocked == "" {
			c.blocked = "blocked by " + f.Name
		}
		if c.cut == "" && !f.SpareInFlight {
			c.cut = "cut in flight by " + f.Name
		}
	}
	c.Latency.Base = addTime(c.Latency.Base, f.Delay)
	c.Latency.Jitter = addTime(c.Latency.Jitter, f.Jitter)
	c.Loss = either(c.Loss, f.Loss)
	c.Duplicate = either(c.Duplicate, f.Duplicate)
	c.Reorder = either(c.Reorder, f.Reorder)
	c.ReorderDelay = max(c.ReorderDelay, f.ReorderDelay)
	if f.Bandwidth > 0 && (c.Bandwidth == 0 || f.Bandwidth < c.Bandwidth) {
		c.Bandwidth = f.Bandwidth
	}
}

// either returns the probability that at least one of two independent events
// happens.
func either(p, q float64) float64 {
	if p == 0 || q == 0 {
		return p + q // exact, where the formula would round
	}
	// The conversion forbids fused multiply-add, which rounds differently on
	// the platforms that have it.
	return 1 - float64((1-p)*(1-q))
}

// addTime adds two durations that are not negative, saturating.
func addTime(a, b time.Duration) time.Duration {
	if a > math.MaxInt64-b {
		return math.MaxInt64
	}
	return a + b
}

type activeFault struct {
	id sim.FaultID
	Fault
}

// Inject adds a fault to the network and traces it. The fault lasts until
// Clear is called with the ID that Inject returns.
func (n *Network) Inject(f Fault) (sim.FaultID, error) {
	if f.Name == "" {
		f.Name = "network fault"
	}
	if err := f.validate(len(n.sim.Nodes())); err != nil {
		return 0, fmt.Errorf("net: fault %q: %w", f.Name, err)
	}
	f.Links = normalize(slices.Clone(f.Links))
	id := n.sim.BeginFault(f.Name, f.String())
	n.faults = append(n.faults, activeFault{id, f})
	n.epoch++
	return id, nil
}

// Clear removes a fault and traces it. It reports false if the network has no
// such fault.
func (n *Network) Clear(id sim.FaultID) bool {
	for i := range n.faults {
		if n.faults[i].id == id {
			n.faults = slices.Delete(n.faults, i, i+1)
			n.epoch++
			n.sim.EndFault(id)
			return true
		}
	}
	return false
}

// Heal removes every fault, oldest first, and returns how many there were.
func (n *Network) Heal() int {
	count := len(n.faults)
	for len(n.faults) > 0 {
		n.Clear(n.faults[0].id)
	}
	return count
}

// ActiveFaults returns the IDs of the faults in force, oldest first.
func (n *Network) ActiveFaults() []sim.FaultID {
	ids := make([]sim.FaultID, len(n.faults))
	for i := range n.faults {
		ids[i] = n.faults[i].id
	}
	return ids
}
