package sim

import (
	"errors"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// ErrNoDisk is returned by every operation on the disk of a run without a
// Config.Disk.
var ErrNoDisk = errors.New("sim: the run has no disks; set Config.Disk")

// ErrCrashed is returned by disk operations of a node that crashed in the
// middle of the current callback, or outside of a callback of the node.
var ErrCrashed = errors.New("sim: the node is not running")

// Disk is a node's file system as an operating system presents it: one flat
// directory of files behind a page cache.
//
// Everything except Sync and SyncDir works on memory. It takes no time, later
// reads see it, and it may or may not survive a power failure. Two things have
// to be made durable separately: the content of a file, with Sync, and the
// directory, with SyncDir. A file whose content was synced but whose creation
// or renaming was not can be gone after a power failure.
//
// Failed operations return an error that wraps one of the errors of io/fs or
// of the disk's package.
type Disk interface {
	// Create adds an empty file. It fails if name exists.
	Create(name string) error
	// WriteAt writes p at offset off, growing the file as needed; a gap reads
	// as zeros. It returns how many bytes were written, which is less than
	// len(p) only together with an error.
	WriteAt(name string, p []byte, off int64) (int, error)
	// Append writes p at the end of a file.
	Append(name string, p []byte) (int, error)
	// ReadAt fills p from offset off. Like io.ReaderAt it returns io.EOF when
	// the file ends before p is full.
	ReadAt(name string, p []byte, off int64) (int, error)
	// ReadFile returns the content of a file.
	ReadFile(name string) ([]byte, error)
	// Truncate changes the size of a file, cutting it off or adding zeros.
	Truncate(name string, size int64) error
	// Size returns the size of a file in bytes.
	Size(name string) (int64, error)
	// Rename gives a file a new name, replacing any file that had it.
	Rename(from, to string) error
	// Remove deletes a file.
	Remove(name string) error
	// List returns the names of all files, sorted.
	List() []string

	// Sync makes the current content of a file durable. It takes time: done
	// runs in a later callback of the node with the result. Only a nil error
	// guarantees anything, and only for what was written before the call to
	// Sync. If the node crashes first, done never runs. done may be nil.
	Sync(name string, done func(ctx Context, err error))
	// SyncDir makes the directory durable: which files exist and what they are
	// called. It completes like Sync.
	SyncDir(done func(ctx Context, err error))
}

// Disks simulates the disks of all nodes of a run. A Disks that also
// implements [Attacher] is attached to the run.
type Disks interface {
	// Mount returns the disk of the node behind d. It is called once per boot.
	Mount(d *Device) Disk
	// Kill is called when the process on a node dies but its operating system
	// survives. Operations in progress will not complete.
	Kill(id NodeID)
	// PowerLoss is called when a node crashes. It decides what is left on the
	// disk, and describes that for the trace; an empty detail means nothing was
	// at stake.
	PowerLoss(id NodeID) (detail string, digest uint64)
}

// DiskFactory builds a run's disks around their own random stream.
type DiskFactory func(r *rng.Rand) Disks

// Disks returns the disks that Config.Disk built, for harness code that
// injects faults or looks at files. It is nil without a Config.Disk.
func (s *Sim) Disks() Disks { return s.disks }

// Device connects a simulated device to one incarnation of a node.
type Device struct{ c *nodeCtx }

// DeviceOf returns the device of the incarnation that ctx belongs to, for nodes
// that are simulated devices themselves. It is nil if ctx does not come from
// this engine.
func DeviceOf(ctx Context) *Device {
	if c, ok := ctx.(*nodeCtx); ok {
		return &Device{c}
	}
	return nil
}

// Node returns the node that the device belongs to.
func (d *Device) Node() NodeID { return d.c.n.id }

// Usable reports whether an operation named op may have an effect now. A false
// result means that the incarnation is dead, or that the node broke the rules
// of [Context], which fails the run.
func (d *Device) Usable(op string) bool { return d.c.usable(op) }

// Now returns the true virtual time.
func (d *Device) Now() time.Duration { return d.c.s.now }

// Trace records an operation of the node on the device. ref links the start
// and the end of an operation that takes time.
func (d *Device) Trace(kind trace.Kind, name string, ref, digest uint64, detail string) {
	d.c.s.emitNode(d.c.n, trace.Event{Kind: kind, Name: name, Ref: ref, Digest: digest, Detail: detail})
}

// Fail ends the run with f, whose Node, At and Seq are filled in, unless the
// incarnation is dead or the run has failed before.
func (d *Device) Fail(f Failure) {
	if d.c.usable("Fail") {
		f.Node = d.c.n.id
		d.c.s.fail(&f)
	}
}

// After schedules the completion of an operation: fn runs after delay as a
// callback of the node. It waits while the node is paused and never happens if
// the node crashes first. The device must trace the completion in fn. After
// returns a number that identifies the operation within the run.
func (d *Device) After(delay time.Duration, fn func(ctx Context)) uint64 {
	s, n := d.c.s, d.c.n
	s.lastTimer++
	t := armedTimer{id: s.lastTimer, device: true, done: fn}
	t.handle = s.push(delay, t.item(n))
	n.timers = append(n.timers, t)
	return uint64(t.id)
}

// noDisk is the disk of nodes in a run without disks.
type noDisk struct{ d *Device }

func (noDisk) Create(string) error                        { return ErrNoDisk }
func (noDisk) WriteAt(string, []byte, int64) (int, error) { return 0, ErrNoDisk }
func (noDisk) Append(string, []byte) (int, error)         { return 0, ErrNoDisk }
func (noDisk) ReadAt(string, []byte, int64) (int, error)  { return 0, ErrNoDisk }
func (noDisk) ReadFile(string) ([]byte, error)            { return nil, ErrNoDisk }
func (noDisk) Truncate(string, int64) error               { return ErrNoDisk }
func (noDisk) Size(string) (int64, error)                 { return 0, ErrNoDisk }
func (noDisk) Rename(string, string) error                { return ErrNoDisk }
func (noDisk) Remove(string) error                        { return ErrNoDisk }
func (noDisk) List() []string                             { return nil }

func (n noDisk) Sync(_ string, done func(Context, error)) { n.SyncDir(done) }

func (n noDisk) SyncDir(done func(Context, error)) {
	if !n.d.Usable("Disk.Sync") {
		return
	}
	n.d.After(0, func(ctx Context) {
		n.d.Trace(trace.KindDiskDone, "", 0, 0, ErrNoDisk.Error())
		if done != nil {
			done(ctx, ErrNoDisk)
		}
	})
}
