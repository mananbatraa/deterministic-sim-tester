package disk

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// Fault makes the disks of some nodes worse for a while. The effects of
// several faults combine: delays add up, an operation succeeds only if it
// survives every source of errors, and the smallest bandwidth counts. A sync
// is subject to the faults in force when it starts.
type Fault struct {
	// Name appears in the trace. Empty means "disk fault".
	Name string
	// Nodes are the nodes concerned.
	Nodes []sim.NodeID
	// Everywhere applies the fault to all nodes, including those added later.
	// Nodes must then be empty.
	Everywhere bool

	// Full leaves no free space. Overwriting existing data still works.
	Full bool
	// WriteError is the probability that an operation that changes a file or
	// the directory fails with ErrIO, without any effect.
	WriteError float64
	// ReadError is the probability that a read fails with ErrIO.
	ReadError float64
	// SyncError is the probability that a sync fails with ErrIO. For a file
	// that means that its unsynced data is lost: some of it may have reached
	// the disk, the rest never will, even if a later sync succeeds. Changes of
	// the directory stay pending instead and a later SyncDir can save them.
	SyncError float64
	// IgnoreSync is the probability that a sync reports success without having
	// written anything, as disks with a volatile cache do. A later sync
	// can still save the data.
	IgnoreSync float64
	// Corrupt is the probability, per sector written by a sync, that one bit
	// is stored wrong. The page cache hides the damage until the next crash.
	Corrupt float64
	// Delay is added to the time of every sync.
	Delay time.Duration
	// Bandwidth caps the bytes per second. Zero means no cap.
	Bandwidth int64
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
	errs = append(errs,
		model.Probability("WriteError", f.WriteError),
		model.Probability("ReadError", f.ReadError),
		model.Probability("SyncError", f.SyncError),
		model.Probability("IgnoreSync", f.IgnoreSync),
		model.Probability("Corrupt", f.Corrupt),
		model.NotNegative("Delay", f.Delay),
		model.NotNegative("Bandwidth", f.Bandwidth),
	)
	err := errors.Join(errs...)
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
	add(f.Full, "full")
	add(f.WriteError > 0, "write errors %v", f.WriteError)
	add(f.ReadError > 0, "read errors %v", f.ReadError)
	add(f.SyncError > 0, "sync errors %v", f.SyncError)
	add(f.IgnoreSync > 0, "ignored syncs %v", f.IgnoreSync)
	add(f.Corrupt > 0, "corruption %v", f.Corrupt)
	add(f.Delay > 0, "delay %v", f.Delay)
	add(f.Bandwidth > 0, "bandwidth %d B/s", f.Bandwidth)
	return strings.Join(parts, ", ")
}

// String describes the effects and the nodes.
func (f Fault) String() string {
	where := "all nodes"
	if !f.Everywhere {
		names := make([]string, len(f.Nodes))
		for i, id := range f.Nodes {
			names[i] = id.String()
		}
		where = strings.Join(names, " ")
	}
	return f.effects() + ": " + where
}

func (f *Fault) covers(id sim.NodeID) bool { return f.Everywhere || slices.Contains(f.Nodes, id) }

type activeFault struct {
	id sim.FaultID
	Fault
}

// condition returns the active faults on a node rolled into one, on top of the
// normal bandwidth.
func (ds *Disks) condition(id sim.NodeID) Fault {
	c := Fault{Bandwidth: ds.cfg.Bandwidth}
	for i := range ds.faults {
		f := &ds.faults[i]
		if !f.covers(id) {
			continue
		}
		c.Full = c.Full || f.Full
		c.WriteError = model.Either(c.WriteError, f.WriteError)
		c.ReadError = model.Either(c.ReadError, f.ReadError)
		c.SyncError = model.Either(c.SyncError, f.SyncError)
		c.IgnoreSync = model.Either(c.IgnoreSync, f.IgnoreSync)
		c.Corrupt = model.Either(c.Corrupt, f.Corrupt)
		c.Delay = model.AddTime(c.Delay, f.Delay)
		if f.Bandwidth > 0 && (c.Bandwidth == 0 || f.Bandwidth < c.Bandwidth) {
			c.Bandwidth = f.Bandwidth
		}
	}
	return c
}

// Inject adds a fault and traces it. The fault lasts until Clear is called
// with the ID that Inject returns.
func (ds *Disks) Inject(f Fault) (sim.FaultID, error) {
	if f.Name == "" {
		f.Name = "disk fault"
	}
	if err := f.Validate(len(ds.sim.Nodes())); err != nil {
		return 0, fmt.Errorf("disk: fault %q: %w", f.Name, err)
	}
	f.Nodes = slices.Clone(f.Nodes)
	slices.Sort(f.Nodes)
	f.Nodes = slices.Compact(f.Nodes)
	id := ds.sim.BeginFault(f.Name, f.String())
	ds.faults = append(ds.faults, activeFault{id, f})
	return id, nil
}

// Clear removes a fault and traces it. It reports false if there is no such
// disk fault. Data that the fault destroyed stays destroyed.
func (ds *Disks) Clear(id sim.FaultID) bool {
	for i := range ds.faults {
		if ds.faults[i].id == id {
			ds.faults = slices.Delete(ds.faults, i, i+1)
			ds.sim.EndFault(id)
			return true
		}
	}
	return false
}

// Heal removes every fault, oldest first, and returns how many there were.
func (ds *Disks) Heal() int {
	count := len(ds.faults)
	for len(ds.faults) > 0 {
		ds.Clear(ds.faults[0].id)
	}
	return count
}

// ActiveFaults returns the IDs of the faults in force, oldest first.
func (ds *Disks) ActiveFaults() []sim.FaultID {
	ids := make([]sim.FaultID, len(ds.faults))
	for i := range ds.faults {
		ids[i] = ds.faults[i].id
	}
	return ids
}

// FlipBits inverts count randomly chosen bits in the durable content of a
// file, as a decaying disk does. The node may be up or down. A running node
// sees the damage at once, except in sectors with unsynced changes, which the
// next sync replaces. It is traced as a fault that begins and ends at once.
//
// An empty name picks one of the durable files that have content. If there is
// none, FlipBits returns an error that wraps ErrNotExist.
func (ds *Disks) FlipBits(id sim.NodeID, name string, count int) error {
	d := ds.lookup(id)
	var f *file
	var r *rng.Rand
	if d != nil {
		r = d.r.Fork(fmt.Sprintf("flip/%d", d.flips+1))
		if name == "" {
			name = pickFile(r.Fork("file"), d.saved)
		}
		f = d.saved.lookup(name)
	}
	switch {
	case f == nil:
		return fmt.Errorf("disk: flip bits of %q on %v: no durable file: %w", name, id, ErrNotExist)
	case count < 1:
		return fmt.Errorf("disk: flip bits of %q on %v: count is %d", name, id, count)
	case len(f.durable) == 0:
		return fmt.Errorf("disk: flip bits of %q on %v: the durable file is empty", name, id)
	}
	d.flips++
	bits := make([]int, count)
	for i := range bits {
		bits[i] = r.Intn(len(f.durable) * 8)
		f.flip(bits[i], ds.cfg.SectorSize)
	}
	d.stats.FlippedBits += uint64(count)
	ds.sim.EndFault(ds.sim.BeginFault("bit flip", fmt.Sprintf("%v %s: bits %v", id, name, bits)))
	return nil
}

// pickFile returns the name of a random file with durable content, or "".
func pickFile(r *rng.Rand, files directory) string {
	var names []string
	for _, e := range files {
		if len(e.file.durable) > 0 {
			names = append(names, e.name)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return rng.Pick(r, names)
}
