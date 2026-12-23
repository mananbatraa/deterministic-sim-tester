// Package wal is a durable log on a simulated disk: values are appended to a
// file, and acknowledged once they are safe.
//
// It shows how much care that takes. The correct version survives torn writes,
// power failures, failed syncs and a full disk. Every [Bug] leaves out one of
// the steps that make it so, each a mistake that real databases have shipped,
// and the simulator finds a run that loses data because of it.
package wal

import (
	"encoding/binary"
	"errors"
	"hash/crc32"
	"slices"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
)

// Bug is a planted mistake.
type Bug uint8

// Planted bugs.
const (
	// None: the log is correct.
	None Bug = iota
	// AckBeforeSync acknowledges a value once it is written, not once it is
	// synced.
	AckBeforeSync
	// NoDirSync creates the log file without making its name durable.
	NoDirSync
	// NoChecksum trusts every record that recovery finds, torn or not.
	NoChecksum
	// RetrySync answers a failed sync with another sync and believes that one.
	// PostgreSQL did so until 2018.
	RetrySync
	// TrustCache continues with the log file found at startup. After a failed
	// sync and a restart of the process, the page cache shows records that are
	// not on the disk and that no sync will ever write.
	TrustCache
	// KeepPartial carries on after a write that ran out of space and leaves
	// half a record in the middle of the log.
	KeepPartial
)

var bugs = [...]struct{ name, about string }{
	None:          {"none", "the log is correct"},
	AckBeforeSync: {"ack-before-sync", "acknowledges a value before it is synced"},
	NoDirSync:     {"no-dir-sync", "does not make the name of the log file durable"},
	NoChecksum:    {"no-checksum", "trusts torn records in recovery"},
	RetrySync:     {"retry-sync", "answers a failed sync with another sync, as PostgreSQL did until 2018"},
	TrustCache:    {"trust-cache", "believes what the page cache shows after a restart"},
	KeepPartial:   {"keep-partial", "carries on after half a record was written to a full disk"},
}

// String returns the bug's name.
func (b Bug) String() string {
	if int(b) < len(bugs) {
		return bugs[b].name
	}
	return "unknown"
}

// About says in one line what the bug does.
func (b Bug) About() string {
	if int(b) < len(bugs) {
		return bugs[b].about
	}
	return ""
}

// Bugs returns all planted bugs.
func Bugs() []Bug {
	return []Bug{AckBeforeSync, NoDirSync, NoChecksum, RetrySync, TrustCache, KeepPartial}
}

// Observer is told what a Log promises to the outside world.
type Observer interface {
	// Recovered is called when the log is ready after a boot, with all values
	// that it contains.
	Recovered(ctx sim.Context, values [][]byte)
	// Appended is called when a value was written as number seq, from 1.
	Appended(ctx sim.Context, seq uint64, value []byte)
	// Acked is called when all values up to seq are promised to be durable.
	Acked(ctx sim.Context, seq uint64)
	// Fatal is called when the log cannot go on. The process should be
	// restarted, which recovers whatever is safe.
	Fatal(ctx sim.Context, err error)
}

// FileName is the name of the log file.
const FileName = "log"

// Log is a node that keeps a durable log.
type Log struct {
	bug     Bug
	obs     Observer
	ready   bool
	last    uint64 // number of the latest value written
	syncing bool
	synced  uint64 // number of the latest value known to be durable
}

// New returns a Log with a planted bug, or a correct one for None.
func New(bug Bug, obs Observer) *Log { return &Log{bug: bug, obs: obs} }

// Ready reports whether the log takes values.
func (l *Log) Ready() bool { return l.ready }

// Start recovers the log.
func (l *Log) Start(ctx sim.Context) {
	data, err := ctx.Disk().ReadFile(FileName)
	if err != nil && !errors.Is(err, disk.ErrNotExist) {
		l.fatal(ctx, err)
		return
	}
	values, size := decode(data, l.bug != NoChecksum)
	ready := func(ctx sim.Context, err error) {
		if err != nil {
			l.fatal(ctx, err)
			return
		}
		l.ready, l.last = true, uint64(len(values))
		l.synced = l.last
		l.obs.Recovered(ctx, values)
	}

	if l.bug == TrustCache && err == nil {
		if err := ctx.Disk().Truncate(FileName, int64(size)); err != nil {
			l.fatal(ctx, err)
			return
		}
		ctx.Disk().Sync(FileName, ready)
		return
	}
	// Write everything to a new file. What the page cache shows need not be on
	// the disk, and only data written again is certain to get there.
	if l.bug == NoDirSync {
		err = replaceWithoutDirSync(ctx, data[:size], ready)
	} else {
		err = disk.Replace(ctx, FileName, data[:size], ready)
	}
	if err != nil {
		l.fatal(ctx, err)
	}
}

func replaceWithoutDirSync(ctx sim.Context, data []byte, done func(sim.Context, error)) error {
	const temp = FileName + ".new"
	d := ctx.Disk()
	if err := d.Remove(temp); err != nil && !errors.Is(err, disk.ErrNotExist) {
		return err
	}
	if err := d.Create(temp); err != nil {
		return err
	}
	if _, err := d.Append(temp, data); err != nil {
		return err
	}
	d.Sync(temp, func(ctx sim.Context, err error) {
		if err == nil {
			err = ctx.Disk().Rename(temp, FileName)
		}
		done(ctx, err)
	})
	return nil
}

// Append adds a value. The observer learns when it is durable. Values that
// arrive before the log is ready are ignored.
func (l *Log) Append(ctx sim.Context, value []byte) {
	if !l.ready {
		return
	}
	if _, err := ctx.Disk().Append(FileName, encode(l.last+1, value)); err != nil {
		if l.bug != KeepPartial {
			l.fatal(ctx, err)
		}
		return
	}
	l.last++
	l.obs.Appended(ctx, l.last, value)
	if l.bug == AckBeforeSync {
		l.obs.Acked(ctx, l.last)
	}
	l.sync(ctx)
}

// sync makes one sync at a time carry all values written before it.
func (l *Log) sync(ctx sim.Context) {
	if l.syncing || l.synced == l.last {
		return
	}
	l.syncing = true
	upTo := l.last
	ctx.Disk().Sync(FileName, func(ctx sim.Context, err error) {
		l.syncing = false
		if !l.ready {
			return
		}
		switch {
		case err == nil:
			l.synced = upTo
			l.obs.Acked(ctx, upTo)
		case l.bug != RetrySync:
			// The data is gone from the disk's point of view. There is no way
			// to save it but to start over.
			l.fatal(ctx, err)
			return
		}
		l.sync(ctx)
	})
}

func (l *Log) fatal(ctx sim.Context, err error) {
	l.ready = false
	l.obs.Fatal(ctx, err)
}

// Receive is unused.
func (l *Log) Receive(sim.Context, sim.NodeID, sim.Message) {}

// Timer is unused.
func (l *Log) Timer(sim.Context, sim.TimerID, string) {}

// A record is the length of the value, a checksum of the rest, the number of
// the value, and the value.
const headerSize = 4 + 4 + 8

func encode(seq uint64, value []byte) []byte {
	b := make([]byte, headerSize, headerSize+len(value))
	binary.BigEndian.PutUint32(b, uint32(len(value)))
	binary.BigEndian.PutUint64(b[8:], seq)
	b = append(b, value...)
	binary.BigEndian.PutUint32(b[4:], crc32.ChecksumIEEE(b[8:]))
	return b
}

// decode returns the values at the start of data up to the first record that
// is damaged, and the size of their records. A run of zeros, which a torn
// append leaves, is not a record: its checksum is wrong and numbers start at 1.
func decode(data []byte, check bool) (values [][]byte, size int) {
	for {
		rest := data[size:]
		if len(rest) < headerSize {
			return values, size
		}
		n := binary.BigEndian.Uint32(rest)
		if uint64(n) > uint64(len(rest)-headerSize) {
			return values, size
		}
		end := headerSize + int(n)
		if check {
			if crc32.ChecksumIEEE(rest[8:end]) != binary.BigEndian.Uint32(rest[4:]) ||
				binary.BigEndian.Uint64(rest[8:]) != uint64(len(values))+1 {
				return values, size
			}
		}
		values = append(values, slices.Clone(rest[headerSize:end]))
		size += end
	}
}
