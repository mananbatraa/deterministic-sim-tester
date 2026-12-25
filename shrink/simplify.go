package shrink

import (
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
)

// place is a node or a link that a fault hits.
type place struct {
	node sim.NodeID
	link net.Link // if the fault is one of the network
}

// placesOf lists where a fault hits, in a run with the given number of nodes.
func placesOf(f *fault.Fault, nodes int) []place {
	var out []place
	if f.Net != nil {
		if !f.Net.Everywhere {
			for _, l := range f.Net.Links {
				out = append(out, place{link: l})
			}
			return out
		}
		for from := range sim.NodeID(nodes) {
			for to := range sim.NodeID(nodes) {
				if from != to {
					out = append(out, place{link: net.Link{From: from, To: to}})
				}
			}
		}
		return out
	}

	ids := slices.Concat(f.Crash, f.Kill, f.Stop, f.Pause)
	everywhere := false
	switch {
	case f.Clock != nil:
		ids, everywhere = f.Clock.Nodes, f.Clock.Everywhere
	case f.Disk != nil:
		ids, everywhere = f.Disk.Nodes, f.Disk.Everywhere
	case f.Flip != nil:
		ids = []sim.NodeID{f.Flip.Node}
	}
	if everywhere {
		ids = nil
		for id := range sim.NodeID(nodes) {
			ids = append(ids, id)
		}
	}
	for _, id := range ids {
		out = append(out, place{node: id})
	}
	return out
}

// setPlaces makes a fault hit only these places. There must be at least one, and
// they must come from placesOf. A bit flip has one place that cannot change.
func setPlaces(f *fault.Fault, places []place) {
	var ids []sim.NodeID
	var links []net.Link
	for _, p := range places {
		if f.Net != nil {
			links = append(links, p.link)
		} else {
			ids = append(ids, p.node)
		}
	}
	switch {
	case len(f.Crash) > 0:
		f.Crash = ids
	case len(f.Kill) > 0:
		f.Kill = ids
	case len(f.Stop) > 0:
		f.Stop = ids
	case len(f.Pause) > 0:
		f.Pause = ids
	case f.Net != nil:
		f.Net.Links, f.Net.Everywhere = links, false
	case f.Clock != nil:
		f.Clock.Nodes, f.Clock.Everywhere = ids, false
	case f.Disk != nil:
		f.Disk.Nodes, f.Disk.Everywhere = ids, false
	}
}

// effect is one of the things that a fault does.
type effect struct {
	// count is 1 if the fault does it, or else 0.
	count int
	// strength is how much, if that can be measured in time.
	strength time.Duration
	// clear stops the fault from doing it.
	clear func()
	// weaken sets a smaller strength. It is nil if there is none.
	weaken func(time.Duration)
}

// effectsOf lists what a fault does. The functions of the effects change f.
func effectsOf(f *fault.Fault) []effect {
	var out []effect
	switch {
	case f.Net != nil:
		n := f.Net
		// Not SpareInFlight: it makes the fault milder, but leaves more to explain.
		out = append(out,
			flag(&n.Block), flag(&n.SpareInFlight), number(&n.Loss), number(&n.Duplicate), number(&n.Reorder), number(&n.Bandwidth),
			amount(&n.Delay), amount(&n.Jitter), amount(&n.ReorderDelay))
	case f.Clock != nil:
		out = append(out, amount(&f.Clock.Jump), amount(&f.Clock.Drift))
	case f.Disk != nil:
		d := f.Disk
		out = append(out, flag(&d.Full), number(&d.WriteError), number(&d.ReadError), number(&d.SyncError),
			number(&d.IgnoreSync), number(&d.Corrupt), number(&d.Bandwidth), amount(&d.Delay))
	}
	return slices.DeleteFunc(out, func(e effect) bool { return e.count == 0 })
}

func flag(v *bool) effect {
	if !*v {
		return effect{}
	}
	return effect{count: 1, clear: func() { *v = false }}
}

func number[T int64 | float64](v *T) effect {
	if *v == 0 {
		return effect{}
	}
	return effect{count: 1, clear: func() { *v = 0 }}
}

// amount is an effect that has a size and perhaps a direction. The drift of a
// clock counts in the time that it gains or loses in a second.
func amount[T time.Duration | clock.PPB](v *T) effect {
	if *v == 0 {
		return effect{}
	}
	sign := T(1)
	if *v < 0 {
		sign = -1
	}
	return effect{
		count: 1, strength: time.Duration(*v * sign),
		clear:  func() { *v = 0 },
		weaken: func(d time.Duration) { *v = T(d) * sign },
	}
}

// earlier returns values to try instead of v, in ascending order. They are at least
// lo, less than v, and round numbers if there is room for that, because
// people have to read them.
func earlier(v, lo time.Duration) []time.Duration {
	if v <= lo {
		return nil
	}
	out := []time.Duration{lo}
	add := func(d time.Duration) {
		if d > lo && d < v {
			out = append(out, d)
		}
	}
	for _, eighths := range []time.Duration{1, 2, 4, 6, 7} {
		add(twoDigits(lo + (v-lo)/8*eighths))
	}
	for unit := 10 * time.Second; unit >= time.Millisecond; unit /= 10 {
		add(v.Truncate(unit))
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// twoDigits rounds a duration down to two decimal digits, and to milliseconds
// if it is longer than one.
func twoDigits(d time.Duration) time.Duration {
	unit := time.Duration(1)
	for d/unit >= 100 {
		unit *= 10
	}
	if d >= time.Millisecond {
		unit = max(unit, time.Millisecond)
	}
	return d.Truncate(unit)
}

// fewer returns numbers to try instead of n, in ascending order, from 1 to n-1. They
// are dense at both ends, so that few rounds are enough wherever the limit is.
func fewer(n int) []int {
	if n < 2 {
		return nil
	}
	out := []int{1, n - 1}
	for part := n / 2; part > 0; part /= 2 {
		out = append(out, part, n-part)
	}
	slices.Sort(out)
	return slices.Compact(out)
}
