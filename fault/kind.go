package fault

import (
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// Kind is a kind of fault that [Generate] can draw. Network, clock and disk
// faults carry it as their name.
type Kind string

// Kinds of fault.
const (
	// Partition splits the nodes: in two, one against the rest, two sides that
	// share a bridge, or a ring in which everyone sees a different majority.
	Partition Kind = "partition"
	// OneWay cuts the links in one direction only.
	OneWay Kind = "one-way partition"
	// SlowLinks adds latency.
	SlowLinks Kind = "slow links"
	// Loss loses packets.
	Loss Kind = "packet loss"
	// Duplication delivers packets twice.
	Duplication Kind = "duplication"
	// Reordering holds packets up while others pass.
	Reordering Kind = "reordering"
	// Throttle limits the bandwidth.
	Throttle Kind = "throttled links"

	// Crash cuts the power of nodes.
	Crash Kind = nameCrash
	// Kill ends processes.
	Kill Kind = nameKill
	// Shutdown asks processes to end, and restarts them later. It is the way in
	// which machines are updated, and only differs from Kill for programs that do
	// something when they are asked, so it is not among [Kinds].
	Shutdown Kind = nameStop
	// Pause freezes processes.
	Pause Kind = namePause

	// ClockJump sets wall clocks wrong.
	ClockJump Kind = "clock jump"
	// ClockDrift makes clocks run fast or slow.
	ClockDrift Kind = "clock drift"

	// SlowDisk makes syncs slow.
	SlowDisk Kind = "slow disk"
	// FullDisk leaves no free space.
	FullDisk Kind = "full disk"
	// DiskErrors makes reads and writes fail.
	DiskErrors Kind = "disk errors"
	// SyncErrors makes syncs fail, which loses the data they should have saved.
	SyncErrors Kind = "sync errors"

	// LostSyncs lets a disk claim to have synced when it has not. It does
	// damage that nothing reports; see Profile.MaxDamaged.
	LostSyncs Kind = "lost syncs"
	// Corruption stores data wrong. It does damage that nothing reports.
	Corruption Kind = "corruption"
	// BitRot flips bits in data that was stored correctly. It does damage that
	// nothing reports.
	BitRot Kind = nameFlip

	// RarePaths turns on [sim.Buggify] for the run.
	RarePaths Kind = "rare paths"
)

// kindInfo says how to draw faults of one kind.
type kindInfo struct {
	kind    Kind
	needs   part
	damages bool // destroys durable data without telling anyone
	special bool // only of use for some targets, so nobody gets it without asking
	stops   bool // stops or freezes processes
	// draw completes a fault, whose times are set. It reports false if the kind
	// makes no sense for the profile, such as a partition of a single node.
	draw func(g *generator, f *Fault) bool
}

// part is the part of a run that a kind of fault acts on.
type part uint8

const (
	partEngine part = iota
	partNet
	partClock
	partDisk
)

// kinds lists every kind. The order decides what happens first when two faults
// begin at the same time.
var kinds = []kindInfo{
	{kind: Partition, needs: partNet, draw: (*generator).partition},
	{kind: OneWay, needs: partNet, draw: (*generator).oneWay},
	{kind: SlowLinks, needs: partNet, draw: links(func(r *rng.Rand, f *net.Fault) {
		scale := rng.Pick(r, []time.Duration{10 * time.Millisecond, 100 * time.Millisecond, time.Second})
		f.Delay, f.Jitter = r.Duration(1, scale), r.Duration(0, scale)
	})},
	{kind: Loss, needs: partNet, draw: links(func(r *rng.Rand, f *net.Fault) { f.Loss = percent(r, 1, 95) })},
	{kind: Duplication, needs: partNet, draw: links(func(r *rng.Rand, f *net.Fault) { f.Duplicate = percent(r, 5, 100) })},
	{kind: Reordering, needs: partNet, draw: links(func(r *rng.Rand, f *net.Fault) {
		f.Reorder = percent(r, 5, 100)
		f.ReorderDelay = r.Duration(time.Millisecond, rng.Pick(r, []time.Duration{50 * time.Millisecond, time.Second}))
	})},
	{kind: Throttle, needs: partNet, draw: links(func(r *rng.Rand, f *net.Fault) {
		f.Bandwidth = rng.Pick(r, []int64{1_000, 10_000, 100_000})
	})},

	{kind: Crash, stops: true, draw: func(g *generator, f *Fault) bool { f.Crash = g.victims(); return true }},
	{kind: Kill, stops: true, draw: func(g *generator, f *Fault) bool { f.Kill = g.victims(); return true }},
	{kind: Shutdown, stops: true, special: true, draw: (*generator).shutdown},
	{kind: Pause, stops: true, draw: func(g *generator, f *Fault) bool { f.Pause = g.victims(); return true }},

	{kind: ClockJump, needs: partClock, draw: func(g *generator, f *Fault) bool {
		scale := rng.Pick(g.r, []time.Duration{100 * time.Millisecond, 10 * time.Second, time.Hour})
		jump := g.r.Duration(1, scale)
		if g.r.Chance(0.5) {
			jump = -jump
		}
		f.Clock = &clock.Fault{Nodes: sorted(g.victims()), Jump: jump}
		return true
	}},
	{kind: ClockDrift, needs: partClock, draw: func(g *generator, f *Fault) bool {
		// From a bad quartz to a clock that has lost its mind.
		scale := rng.Pick(g.r, []clock.PPB{200 * clock.PPM, 10_000 * clock.PPM, 300_000 * clock.PPM})
		drift := clock.PPB(g.r.IntRange(1, int(scale)))
		if g.r.Chance(0.5) {
			drift = -drift
		}
		f.Clock = &clock.Fault{Nodes: sorted(g.victims()), Drift: drift}
		return true
	}},

	{kind: SlowDisk, needs: partDisk, draw: disks(func(r *rng.Rand, f *disk.Fault) {
		f.Delay = r.Duration(1, rng.Pick(r, []time.Duration{10 * time.Millisecond, 100 * time.Millisecond, time.Second}))
	})},
	{kind: FullDisk, needs: partDisk, draw: disks(func(_ *rng.Rand, f *disk.Fault) { f.Full = true })},
	{kind: DiskErrors, needs: partDisk, draw: disks(func(r *rng.Rand, f *disk.Fault) {
		p := percent(r, 1, 100)
		switch r.Intn(3) {
		case 0:
			f.ReadError = p
		case 1:
			f.WriteError = p
		case 2:
			f.ReadError, f.WriteError = p, p
		}
	})},
	{kind: SyncErrors, needs: partDisk, draw: disks(func(r *rng.Rand, f *disk.Fault) { f.SyncError = percent(r, 5, 100) })},

	{kind: LostSyncs, needs: partDisk, damages: true, draw: disks(func(r *rng.Rand, f *disk.Fault) { f.IgnoreSync = percent(r, 5, 100) })},
	{kind: Corruption, needs: partDisk, damages: true, draw: disks(func(r *rng.Rand, f *disk.Fault) { f.Corrupt = percent(r, 1, 50) })},
	{kind: BitRot, needs: partDisk, damages: true, draw: func(g *generator, f *Fault) bool {
		f.For = 0
		f.Flip = &Flip{Node: rng.Pick(g.r, g.targets), Bits: g.r.IntRange(1, 3)}
		return true
	}},

	// Not a timed fault: Generate treats it on its own.
	{kind: RarePaths},
}

func lookup(k Kind) (kindInfo, bool) {
	i := slices.IndexFunc(kinds, func(info kindInfo) bool { return info.kind == k })
	if i < 0 {
		return kindInfo{}, false
	}
	return kinds[i], true
}

// percent draws a probability as a whole number of percent, which keeps plans
// readable.
func percent(r *rng.Rand, lo, hi int) float64 { return float64(r.IntRange(lo, hi)) / 100 }

// Kinds returns every kind that is safe to use without further thought: the
// nodes can tell that something went wrong, so a correct system copes. The rest
// destroy data silently, see [DamagingKinds], or need a program that is made for them, see [SpecialKinds].
func Kinds() []Kind { return kindsWhere(func(k kindInfo) bool { return !k.damages && !k.special }) }

// DamagingKinds returns the kinds that destroy durable data without telling
// anyone. No system survives them on every replica.
func DamagingKinds() []Kind { return kindsWhere(func(k kindInfo) bool { return k.damages }) }

// SpecialKinds returns the kinds that only make sense for some programs.
func SpecialKinds() []Kind { return kindsWhere(func(k kindInfo) bool { return k.special }) }

// Supported returns those of [Kinds] that the network, clocks and disks of a
// run can carry out.
func Supported(s *sim.Sim) []Kind {
	_, hasNet := net.Of(s)
	_, hasClock := clock.Of(s)
	_, hasDisk := disk.Of(s)
	has := [...]bool{partEngine: true, partNet: hasNet, partClock: hasClock, partDisk: hasDisk}
	return kindsWhere(func(k kindInfo) bool { return !k.damages && !k.special && has[k.needs] })
}

func kindsWhere(keep func(kindInfo) bool) []Kind {
	var names []Kind
	for _, k := range kinds {
		if keep(k) {
			names = append(names, k.kind)
		}
	}
	return names
}
