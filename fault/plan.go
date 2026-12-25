package fault

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
)

// Plan is everything that goes wrong in a run. The zero value is a run without
// faults.
type Plan struct {
	// Faults are the faults, in any order. What happens at the same time
	// happens in the order of this list.
	Faults []Fault
	// Heal is when all trouble ends: every fault is over, every node is up and
	// running, wall clocks are right and Buggify is off. Zero means never.
	// Packets and disk syncs that are under way keep the delay they were given,
	// so allow for the longest delays before you expect progress.
	Heal time.Duration
	// Buggify, if set, switches on the rare paths in the code under test, from
	// the start until Heal.
	Buggify *sim.Buggify
}

// Fault is one entry of a plan. Exactly one of the fields after For is set.
type Fault struct {
	// At is when the fault begins.
	At time.Duration
	// For is how long it lasts. Zero means until the plan heals, or forever if
	// it does not.
	For time.Duration

	// Crash cuts the power of these nodes and restarts them when the fault
	// ends. A node hit by several crashes and kills stays down until the last
	// one ends.
	Crash []sim.NodeID
	// Kill ends the processes of these nodes and restarts them when the fault
	// ends. Unsynced data survives.
	Kill []sim.NodeID
	// Stop asks the processes of these nodes to end, like SIGTERM, and kills and
	// restarts them when the fault ends. So For is the time that a node has to
	// finish and the time that it is away together. See [sim.Sim.Terminate].
	Stop []sim.NodeID
	// Pause freezes these nodes. It affects the processes that are running when
	// it begins, not those started later.
	Pause []sim.NodeID
	// Net makes links worse. The run needs a sim/net network.
	Net *net.Fault
	// Clock disturbs clocks. The run needs sim/clock clocks.
	Clock *clock.Fault
	// Disk makes disks worse. The run needs sim/disk disks.
	Disk *disk.Fault
	// Flip damages durable data at once, so For must be zero. The run needs
	// sim/disk disks.
	Flip *Flip
}

// Flip inverts random bits on a disk.
type Flip struct {
	// Node is the node concerned.
	Node sim.NodeID
	// File is the name of the file. Empty means any durable file. If there is
	// no such file with durable content when the time comes, nothing happens.
	File string
	// Bits is how many bits to invert.
	Bits int
}

// String describes the flip.
func (f Flip) String() string {
	file := f.File
	if file == "" {
		file = "any file"
	}
	return fmt.Sprintf("%d bits: %v %s", f.Bits, f.Node, file)
}

// names of the actions, as they appear in traces and errors.
const (
	nameCrash = "crash"
	nameKill  = "kill"
	nameStop  = "shutdown"
	namePause = "pause"
	nameNet   = "network fault"
	nameClock = "clock fault"
	nameDisk  = "disk fault"
	nameFlip  = "bit flip"
)

// Name returns what kind of fault this is: the name given to a network, clock
// or disk fault, or "crash", "kill", "shutdown", "pause" or "bit flip".
func (f *Fault) Name() string {
	custom := ""
	name := ""
	switch {
	case len(f.Crash) > 0:
		name = nameCrash
	case len(f.Kill) > 0:
		name = nameKill
	case len(f.Stop) > 0:
		name = nameStop
	case len(f.Pause) > 0:
		name = namePause
	case f.Net != nil:
		name, custom = nameNet, f.Net.Name
	case f.Clock != nil:
		name, custom = nameClock, f.Clock.Name
	case f.Disk != nil:
		name, custom = nameDisk, f.Disk.Name
	case f.Flip != nil:
		name = nameFlip
	default:
		name = "nothing"
	}
	if custom != "" {
		return custom
	}
	return name
}

// String describes the fault on one line.
func (f Fault) String() string {
	span := f.At.String()
	if f.Flip == nil {
		if f.For > 0 {
			span += " for " + f.For.String()
		} else {
			span += " to the end"
		}
	}
	return span + ": " + f.Name() + f.detail()
}

func (f *Fault) detail() string {
	switch {
	case f.Net != nil:
		return " (" + f.Net.String() + ")"
	case f.Clock != nil:
		return " (" + f.Clock.String() + ")"
	case f.Disk != nil:
		return " (" + f.Disk.String() + ")"
	case f.Flip != nil:
		return " (" + f.Flip.String() + ")"
	}
	if nodes := f.processes(); len(nodes) > 0 {
		return " (" + formatNodes(nodes) + ")"
	}
	return ""
}

// processes returns the nodes whose process the fault stops or freezes.
func (f *Fault) processes() []sim.NodeID {
	switch {
	case len(f.Crash) > 0:
		return f.Crash
	case len(f.Kill) > 0:
		return f.Kill
	case len(f.Stop) > 0:
		return f.Stop
	default:
		return f.Pause
	}
}

func formatNodes(nodes []sim.NodeID) string {
	names := make([]string, len(nodes))
	for i, id := range nodes {
		names[i] = id.String()
	}
	return strings.Join(names, " ")
}

// String lists the faults, one per line.
func (p Plan) String() string {
	var b strings.Builder
	for _, f := range p.Faults {
		fmt.Fprintln(&b, f)
	}
	if p.Buggify != nil {
		fmt.Fprintf(&b, "buggify: activate %v, fire %v", p.Buggify.Activate, p.Buggify.Fire)
		if len(p.Buggify.Only) > 0 {
			fmt.Fprintf(&b, ", only %s", strings.Join(p.Buggify.Only, " "))
		}
		fmt.Fprintln(&b)
	}
	if p.Heal > 0 {
		fmt.Fprintf(&b, "%v: heal\n", p.Heal)
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// Clone returns a deep copy of the plan.
func (p Plan) Clone() Plan {
	p.Faults = slices.Clone(p.Faults)
	for i := range p.Faults {
		f := &p.Faults[i]
		f.Crash, f.Kill = slices.Clone(f.Crash), slices.Clone(f.Kill)
		f.Stop, f.Pause = slices.Clone(f.Stop), slices.Clone(f.Pause)
		if f.Net = clone(f.Net); f.Net != nil {
			f.Net.Links = slices.Clone(f.Net.Links)
		}
		if f.Clock = clone(f.Clock); f.Clock != nil {
			f.Clock.Nodes = slices.Clone(f.Clock.Nodes)
		}
		if f.Disk = clone(f.Disk); f.Disk != nil {
			f.Disk.Nodes = slices.Clone(f.Disk.Nodes)
		}
		f.Flip = clone(f.Flip)
	}
	if p.Buggify = clone(p.Buggify); p.Buggify != nil {
		p.Buggify.Only = slices.Clone(p.Buggify.Only)
	}
	return p
}

func clone[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// Validate checks the plan for a run with the given number of nodes.
func (p Plan) Validate(nodes int) error {
	var errs []error
	if err := model.NotNegative("Heal", p.Heal); err != nil {
		errs = append(errs, fmt.Errorf("fault: %w", err))
	}
	if p.Buggify != nil {
		errs = append(errs, p.Buggify.Validate())
	}
	for i := range p.Faults {
		f := &p.Faults[i]
		err := f.validate(nodes)
		if p.Heal > 0 && f.At >= p.Heal {
			err = errors.Join(err, fmt.Errorf("it begins at %v, but the plan heals at %v", f.At, p.Heal))
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("fault: entry %d (%s): %w", i, f.Name(), err))
		}
	}
	return errors.Join(errs...)
}

func (f *Fault) validate(nodes int) error {
	errs := []error{model.NotNegative("At", f.At), model.NotNegative("For", f.For)}
	set := 0
	for _, ids := range [][]sim.NodeID{f.Crash, f.Kill, f.Stop, f.Pause} {
		if len(ids) == 0 {
			continue
		}
		set++
		for i, id := range ids {
			errs = append(errs, validNode(id, nodes))
			if slices.Contains(ids[:i], id) {
				errs = append(errs, fmt.Errorf("node %v is listed twice", id))
			}
		}
	}
	if f.Net != nil {
		set++
		errs = append(errs, f.Net.Validate(nodes))
	}
	if f.Clock != nil {
		set++
		errs = append(errs, f.Clock.Validate(nodes))
	}
	if f.Disk != nil {
		set++
		errs = append(errs, f.Disk.Validate(nodes))
	}
	if f.Flip != nil {
		set++
		errs = append(errs, validNode(f.Flip.Node, nodes))
		if f.Flip.Bits < 1 || f.Flip.Bits > maxFlipBits {
			errs = append(errs, fmt.Errorf("a flip of %d bits, want between 1 and %d", f.Flip.Bits, maxFlipBits))
		}
		if f.For != 0 {
			errs = append(errs, errors.New("a bit flip has no duration"))
		}
	}
	if set != 1 {
		errs = append(errs, fmt.Errorf("the entry has %d actions, want one", set))
	}
	return errors.Join(errs...)
}

// maxFlipBits keeps a typo in a plan from filling the memory.
const maxFlipBits = 1 << 20

func validNode(id sim.NodeID, nodes int) error {
	if id < 0 || int(id) >= nodes {
		return fmt.Errorf("unknown node %v, there are %d", id, nodes)
	}
	return nil
}
