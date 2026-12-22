package disk

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"

	"github.com/mananbatraa/deterministic-sim-tester/internal/canon"
	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// mount is a node's disk as seen by one incarnation of the node.
type mount struct {
	ds  *Disks
	n   *node
	dev *sim.Device
}

// change starts an operation op that modifies the disk. It returns the file
// called name, or nil if there is none.
func (m *mount) change(op, name string) (*file, error) {
	if !m.dev.Usable("Disk." + op) {
		return nil, sim.ErrCrashed
	}
	luck := m.n.writes.Uint64()
	if name == "" {
		return nil, ErrInvalid
	}
	if model.Chance(luck, m.ds.condition(m.dev.Node()).WriteError) {
		m.n.stats.WriteErrors++
		return nil, ErrIO
	}
	return m.n.files.lookup(name), nil
}

// done traces an operation and wraps its error.
func (m *mount) done(op, name, detail string, digest uint64, err error) error {
	if errors.Is(err, sim.ErrCrashed) {
		return err
	}
	if err != nil {
		if errors.Is(err, ErrNoSpace) {
			m.n.stats.NoSpace++
		}
		err = &fs.PathError{Op: op, Path: name, Err: err}
		detail += ": " + errors.Unwrap(err).Error()
	}
	m.dev.Trace(trace.KindDisk, name, 0, digest, detail)
	return err
}

func (m *mount) commit(c dirChange) {
	m.n.seq++
	c.seq = m.n.seq
	m.n.files.apply(c)
	m.n.changes = append(m.n.changes, c)
}

func (m *mount) Create(name string) error {
	f, err := m.change("Create", name)
	switch {
	case err != nil:
	case f != nil:
		err = ErrExist
	default:
		m.commit(dirChange{added: name, file: &file{}})
	}
	return m.done("create", name, "create", 0, err)
}

func (m *mount) WriteAt(name string, p []byte, off int64) (int, error) {
	f, err := m.change("WriteAt", name)
	return m.write("write", name, f, p, off, err)
}

func (m *mount) Append(name string, p []byte) (int, error) {
	f, err := m.change("Append", name)
	var off int64
	if f != nil {
		off = int64(len(f.cache))
	}
	return m.write("append", name, f, p, off, err)
}

func (m *mount) write(op, name string, f *file, p []byte, off int64, err error) (int, error) {
	n := 0
	switch {
	case err != nil:
	case f == nil:
		err = ErrNotExist
	case off < 0:
		err = ErrInvalid
	default:
		if n = len(p); n > 0 {
			// What fits is written, as POSIX has it.
			n = int(min(int64(n), max(m.limit(f)-off, 0)))
		}
		if n < len(p) {
			err = ErrNoSpace
		}
		m.resize(f, func() {
			m.n.seq++
			f.write(m.n.seq, int(off), p[:n], m.ds.cfg.SectorSize, m.versionLimit())
		})
		m.n.stats.BytesWritten += uint64(n)
		if err == nil {
			m.n.stats.Writes++
		}
	}
	return n, m.done(op, name, fmt.Sprintf("%s %d bytes at %d", op, n, off), canon.Hash64(p[:n]), err)
}

// versionLimit returns how many unsynced states to remember, or 0 for all.
func (m *mount) versionLimit() int {
	if m.n.inFlight > 0 {
		return 0
	}
	return m.ds.maxVersions
}

// limit returns the largest size that f can have.
func (m *mount) limit(f *file) int64 {
	size := m.ds.cfg.SectorSize
	free := 0
	if !m.ds.condition(m.dev.Node()).Full {
		free = max(int(m.ds.cfg.Capacity)/size-m.n.used, 0)
	}
	return int64(sectorsFor(len(f.cache), size)+free) * int64(size)
}

// resize runs an operation on f and keeps track of the space it takes.
func (m *mount) resize(f *file, op func()) {
	before := sectorsFor(len(f.cache), m.ds.cfg.SectorSize)
	op()
	m.n.used += sectorsFor(len(f.cache), m.ds.cfg.SectorSize) - before
}

func (m *mount) Truncate(name string, size int64) error {
	f, err := m.change("Truncate", name)
	switch {
	case err != nil:
	case f == nil:
		err = ErrNotExist
	case size < 0:
		err = ErrInvalid
	case size > m.limit(f):
		err = ErrNoSpace
	default:
		m.resize(f, func() {
			m.n.seq++
			f.truncate(m.n.seq, int(size), m.ds.cfg.SectorSize, m.versionLimit())
		})
	}
	return m.done("truncate", name, fmt.Sprintf("truncate to %d", size), 0, err)
}

func (m *mount) Rename(from, to string) error {
	f, err := m.change("Rename", from)
	switch {
	case err != nil:
	case f == nil:
		err = ErrNotExist
	case to == "":
		err = ErrInvalid
	case from != to:
		m.release(to)
		m.commit(dirChange{removed: from, added: to, file: f})
	}
	return m.done("rename", from, "rename to "+to, 0, err)
}

func (m *mount) Remove(name string) error {
	f, err := m.change("Remove", name)
	switch {
	case err != nil:
	case f == nil:
		err = ErrNotExist
	default:
		m.release(name)
		m.commit(dirChange{removed: name})
	}
	return m.done("remove", name, "remove", 0, err)
}

// release gives back the space of a file that is about to go away.
func (m *mount) release(name string) {
	if f := m.n.files.lookup(name); f != nil {
		m.n.used -= sectorsFor(len(f.cache), m.ds.cfg.SectorSize)
	}
}

// read starts an operation op that reads a file. Only failures are traced:
// a successful read has no effect that the trace would not show otherwise.
func (m *mount) read(op, name string) (*file, error) {
	if !m.dev.Usable("Disk." + op) {
		return nil, sim.ErrCrashed
	}
	luck := m.n.reads.Uint64()
	f := m.n.files.lookup(name)
	var err error
	switch {
	case f == nil:
		err = ErrNotExist
	case model.Chance(luck, m.ds.condition(m.dev.Node()).ReadError):
		m.n.stats.ReadErrors++
		err = ErrIO
	default:
		return f, nil
	}
	return nil, m.done("read", name, "read", 0, err)
}

func (m *mount) ReadAt(name string, p []byte, off int64) (int, error) {
	f, err := m.read("ReadAt", name)
	if err != nil {
		return 0, err
	}
	if off < 0 {
		return 0, m.done("read", name, "read", 0, ErrInvalid)
	}
	n := 0
	if off < int64(len(f.cache)) {
		n = copy(p, f.cache[off:])
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}

func (m *mount) ReadFile(name string) ([]byte, error) {
	f, err := m.read("ReadFile", name)
	if err != nil {
		return nil, err
	}
	return append([]byte{}, f.cache...), nil
}

func (m *mount) Size(name string) (int64, error) {
	if !m.dev.Usable("Disk.Size") {
		return 0, sim.ErrCrashed
	}
	f := m.n.files.lookup(name)
	if f == nil {
		return 0, m.done("stat", name, "stat", 0, ErrNotExist)
	}
	return int64(len(f.cache)), nil
}

func (m *mount) List() []string {
	if !m.dev.Usable("Disk.List") {
		return nil
	}
	return m.n.list()
}

func (m *mount) Sync(name string, done func(ctx sim.Context, err error)) {
	if !m.dev.Usable("Disk.Sync") {
		return
	}
	n, size, limit := m.n, m.ds.cfg.SectorSize, m.n.seq
	op := syncOp{name: name, what: "sync", done: done}
	if f := n.files.lookup(name); f == nil {
		op.missing = true
	} else {
		op.sectors = f.dirtyUpTo(limit)
		op.save = func(corrupt float64) {
			written, _ := f.settle(limit, size, everything)
			if corrupt > 0 {
				n.corrupt(f, written, size, corrupt)
			}
		}
		op.lose = func() {
			n.failures++
			f.settle(limit, size, n.luck(CrashRandom, "failure", n.failures).state)
		}
	}
	m.start(op)
}

func (m *mount) SyncDir(done func(ctx sim.Context, err error)) {
	if !m.dev.Usable("Disk.SyncDir") {
		return
	}
	n, limit := m.n, m.n.seq
	op := syncOp{what: "sync directory", done: done}
	if len(n.changes) > 0 {
		op.sectors = 1
	}
	op.save = func(float64) {
		for len(n.changes) > 0 && n.changes[0].seq <= limit {
			n.saved.apply(n.changes[0])
			n.changes = slices.Delete(n.changes, 0, 1)
		}
	}
	op.lose = func() {}
	m.start(op)
}

// syncOp is a sync of a file or of the directory.
type syncOp struct {
	name, what string
	missing    bool                  // there is no such file
	sectors    int                   // to transfer
	save       func(corrupt float64) // makes the data durable
	lose       func()                // what a failure does to the data
	done       func(ctx sim.Context, err error)
}

// The random values of one sync. Every sync draws all of them, needed or not;
// see the package comment.
const (
	diceSyncError = iota
	diceIgnore
	diceLatency
	diceCount = diceLatency + model.LatencyDice
)

// start queues a sync behind those in progress and schedules its completion.
func (m *mount) start(op syncOp) {
	n, now, cond := m.n, m.dev.Now(), m.ds.condition(m.dev.Node())
	var dice [diceCount]uint64
	for i := range dice {
		dice[i] = n.sync.Uint64()
	}
	end := now
	if !op.missing {
		end = max(now, n.busyUntil)
		if cond.Bandwidth > 0 {
			end = model.AddTime(end, model.Transmission(uint64(op.sectors)*uint64(m.ds.cfg.SectorSize), cond.Bandwidth))
		}
		end = model.AddTime(end, model.AddTime(cond.Delay, m.ds.cfg.SyncLatency.Sample(dice[diceLatency:])))
		n.busyUntil = end
	}
	n.inFlight++
	var id uint64
	id = m.dev.After(end-now, func(ctx sim.Context) {
		n.inFlight--
		n.stats.Syncs++
		var err error
		result := "ok"
		switch {
		case op.missing:
			err = ErrNotExist
		case model.Chance(dice[diceSyncError], cond.SyncError):
			n.stats.SyncErrors++
			op.lose()
			err = ErrIO
		case model.Chance(dice[diceIgnore], cond.IgnoreSync):
			n.stats.IgnoredSyncs++
			result = "ok, but nothing was written"
		default:
			op.save(cond.Corrupt)
		}
		if err != nil {
			err = &fs.PathError{Op: "sync", Path: op.name, Err: err}
			result = errors.Unwrap(err).Error()
		}
		m.dev.Trace(trace.KindDiskDone, op.name, id, 0, op.what+": "+result)
		if op.done != nil {
			op.done(ctx, err)
		}
	})
	m.dev.Trace(trace.KindDisk, op.name, id, 0, fmt.Sprintf("%s: %d sectors", op.what, op.sectors))
}

// corrupt stores a wrong bit in some of the sectors just written. The page
// cache still has the right data.
func (n *node) corrupt(f *file, written []int, sectorSize int, chance float64) {
	n.flips++
	r := n.r.Fork(fmt.Sprintf("corrupt/%d", n.flips))
	for _, i := range written {
		hit, bit := r.Chance(chance), r.Uint64()
		start := i * sectorSize
		size := min(start+sectorSize, len(f.durable)) - start
		if hit && size > 0 {
			b := int(bit % uint64(size*8))
			f.durable[start+b/8] ^= 1 << (b % 8)
			n.stats.FlippedBits++
		}
	}
}
