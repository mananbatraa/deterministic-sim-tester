package disk

import (
	"errors"
	"fmt"
	"io/fs"
	"math"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/canon"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// Errors of disk operations. They arrive wrapped in a *fs.PathError; use
// errors.Is.
var (
	// ErrNotExist: there is no such file.
	ErrNotExist = fs.ErrNotExist
	// ErrExist: the file exists already.
	ErrExist = fs.ErrExist
	// ErrInvalid: an argument makes no sense, such as a negative offset.
	ErrInvalid = fs.ErrInvalid
	// ErrNoSpace: the disk is full.
	ErrNoSpace = errors.New("no space left on device")
	// ErrIO: the disk failed to read or write.
	ErrIO = errors.New("input/output error")
)

// Stats counts what happened to one disk.
type Stats struct {
	// Writes counts successful writes to files, BytesWritten their bytes.
	Writes, BytesWritten uint64
	// Syncs counts completed syncs of files and of the directory.
	Syncs uint64
	// WriteErrors, ReadErrors and SyncErrors count injected ErrIO.
	WriteErrors, ReadErrors, SyncErrors uint64
	// NoSpace counts operations that failed for lack of space.
	NoSpace uint64
	// IgnoredSyncs counts syncs that reported success and did nothing.
	IgnoredSyncs uint64
	// UnsafeCrashes counts power failures that hit unsynced data, TornCrashes
	// those among them that kept some of it and lost some.
	UnsafeCrashes, TornCrashes uint64
	// FlippedBits counts bits that were stored wrong.
	FlippedBits uint64
}

// node is the disk of one node.
type node struct {
	r                   *rng.Rand
	writes, reads, sync *rng.Rand

	files   directory   // as the operating system shows it
	saved   directory   // as it is on the disk
	changes []dirChange // from saved to files, oldest first
	seq     uint64      // of the latest change to a file or the directory
	used    int         // sectors taken up by files

	busyUntil time.Duration // when the disk is done with all syncs so far
	inFlight  int           // syncs in progress

	crashes, failures, flips uint64 // number the streams for rare events
	stats                    Stats
}

// Disks are the disks of one run. Its methods may be called from harness code
// at any time during the run.
type Disks struct {
	cfg    Config
	r      *rng.Rand
	sim    *sim.Sim
	nodes  []*node
	faults []activeFault

	maxVersions int // see file.write
}

var (
	_ sim.Disks    = (*Disks)(nil)
	_ sim.Attacher = (*Disks)(nil)
	_ sim.Disk     = (*mount)(nil)
)

// defaultMaxVersions bounds the memory for data that is overwritten again and
// again without a sync. It leaves crashes plenty of states to choose from.
const defaultMaxVersions = 16

// New checks cfg and returns a factory for sim.Config.Disk. [Of] gets the
// disks back from a run.
func New(cfg Config) (sim.DiskFactory, error) {
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("disk: %w", err)
	}
	if cfg.SectorSize == 0 {
		cfg.SectorSize = DefaultSectorSize
	}
	if cfg.Capacity == 0 {
		cfg.Capacity = DefaultCapacity
	}
	return func(r *rng.Rand) sim.Disks { return &Disks{cfg: cfg, r: r, maxVersions: defaultMaxVersions} }, nil
}

// Of returns the Disks of a run, or false if the run uses another kind or
// none.
func Of(s *sim.Sim) (*Disks, bool) {
	ds, ok := s.Disks().(*Disks)
	return ds, ok
}

// Attach implements sim.Attacher.
func (ds *Disks) Attach(s *sim.Sim) { ds.sim = s }

// lookup returns the disk of a node, or nil if the node never booted.
func (ds *Disks) lookup(id sim.NodeID) *node {
	if id < 0 || int(id) >= len(ds.nodes) {
		return nil
	}
	return ds.nodes[id]
}

// Mount implements sim.Disks.
func (ds *Disks) Mount(dev *sim.Device) sim.Disk {
	id := dev.Node()
	for int(id) >= len(ds.nodes) {
		ds.nodes = append(ds.nodes, nil)
	}
	if ds.nodes[id] == nil {
		r := ds.r.Fork(fmt.Sprintf("node/%d", int(id)))
		ds.nodes[id] = &node{r: r, writes: r.Fork("write"), reads: r.Fork("read"), sync: r.Fork("sync")}
	}
	return &mount{ds: ds, n: ds.nodes[id], dev: dev}
}

// Kill implements sim.Disks.
func (ds *Disks) Kill(id sim.NodeID) {
	if n := ds.lookup(id); n != nil {
		n.inFlight = 0
	}
}

// PowerLoss implements sim.Disks.
func (ds *Disks) PowerLoss(id sim.NodeID) (detail string, digest uint64) {
	n := ds.lookup(id)
	if n == nil {
		return "", 0
	}
	n.inFlight, n.busyUntil = 0, 0
	n.crashes++
	pick := n.luck(ds.cfg.Crash, "crash", n.crashes)

	changes := len(n.changes)
	kept := pick.prefix(changes)
	for _, c := range n.changes[:kept] {
		n.saved.apply(c)
	}
	n.changes = nil

	dirty, stale, unsafe := 0, 0, changes > 0
	for _, e := range n.saved {
		if !e.file.clean() {
			unsafe = true
			dirty += len(e.file.dirty)
			_, s := e.file.settle(math.MaxUint64-1, ds.cfg.SectorSize, pick.state)
			stale += s
		}
		e.file.reload()
	}
	n.files = slices.Clone(n.saved)
	n.used = 0
	for _, e := range n.files {
		n.used += sectorsFor(len(e.file.cache), ds.cfg.SectorSize)
	}
	if !unsafe {
		return "", 0
	}
	n.stats.UnsafeCrashes++
	if total, lost := dirty+changes, stale+changes-kept; lost > 0 && lost < total {
		n.stats.TornCrashes++
	}
	return fmt.Sprintf("kept %d of %d directory changes and %d of %d unsynced sectors", kept, changes, dirty-stale, dirty), n.digest()
}

// digest identifies the content of the disk.
func (n *node) digest() uint64 {
	var b []byte
	for _, e := range n.saved {
		b = append(b, e.name...)
		b = fmt.Appendf(b, "\x00%d\x00", len(e.file.durable))
		b = append(b, e.file.durable...)
	}
	return canon.Hash64(b)
}

// luck decides which unsynced changes reached the disk. Each time it favours
// keeping or losing data to a different degree, because outcomes such as
// "everything was lost" would hardly ever come up otherwise.
type luck struct {
	r    *rng.Rand
	keep float64
}

func (n *node) luck(policy CrashPolicy, event string, count uint64) luck {
	l := luck{r: n.r.Fork(fmt.Sprintf("%s/%d", event, count))}
	switch policy {
	case CrashLoseAll:
	case CrashKeepAll:
		l.keep = 1
	default:
		l.keep = rng.Pick(l.r, []float64{0, 0.1, 0.5, 0.9, 1})
	}
	return l
}

// state picks one of the n+1 states that n successive changes went through.
func (l luck) state(n int) int {
	switch {
	case n == 0 || !l.r.Chance(l.keep):
		return 0
	case l.keep == 1:
		return n
	}
	return l.r.IntRange(1, n)
}

// prefix picks how many of n changes of the directory happened.
func (l luck) prefix(n int) int {
	switch l.keep {
	case 0:
		return 0
	case 1:
		return n
	}
	return l.r.IntRange(0, n)
}

// Files returns the names of the files that a node sees, or would see if it
// were up, in order.
func (ds *Disks) Files(id sim.NodeID) []string {
	n := ds.lookup(id)
	if n == nil {
		return nil
	}
	return n.list()
}

// Content returns a copy of a file as the node sees it, or false if there is
// no such file. It is not subject to faults.
func (ds *Disks) Content(id sim.NodeID, name string) ([]byte, bool) {
	if n := ds.lookup(id); n != nil {
		if f := n.files.lookup(name); f != nil {
			return append([]byte{}, f.cache...), true
		}
	}
	return nil, false
}

// Durable returns a copy of the durable content of a file, which is what a
// power failure would leave if it lost everything unsynced.
func (ds *Disks) Durable(id sim.NodeID, name string) ([]byte, bool) {
	if n := ds.lookup(id); n != nil {
		if f := n.saved.lookup(name); f != nil {
			return append([]byte{}, f.durable...), true
		}
	}
	return nil, false
}

// Stats returns the counters of a node's disk.
func (ds *Disks) Stats(id sim.NodeID) Stats {
	if n := ds.lookup(id); n != nil {
		return n.stats
	}
	return Stats{}
}

// BusyUntil returns when a node's disk is done with all syncs that have been asked for so
// far. A killed process leaves its syncs behind, and those of the next one wait for them.
func (ds *Disks) BusyUntil(id sim.NodeID) time.Duration {
	if n := ds.lookup(id); n != nil {
		return n.busyUntil
	}
	return 0
}

func (n *node) list() []string {
	names := make([]string, len(n.files))
	for i, e := range n.files {
		names[i] = e.name
	}
	return names
}
