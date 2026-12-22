package disk

import (
	"errors"
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
)

// Latency describes how long a sync takes, apart from the transfer: Base, plus
// a uniformly random part of Jitter, plus, for a TailChance fraction of syncs,
// an exponential delay with mean TailMean and at most TailMax.
type Latency = model.Latency

// Defaults for the fields of Config.
const (
	DefaultSectorSize = 512
	DefaultCapacity   = 64 << 20
)

// Limits for the fields of Config.
const (
	maxSectorSize = 1 << 20
	maxCapacity   = 1 << 30
)

// CrashPolicy says what a power failure does to unsynced data.
type CrashPolicy uint8

// Crash policies.
const (
	// CrashRandom leaves any state that the sync calls allow. Some crashes lose
	// everything, some keep everything, most fall in between.
	CrashRandom CrashPolicy = iota
	// CrashLoseAll loses everything unsynced.
	CrashLoseAll
	// CrashKeepAll keeps everything, as if the machine never lost power.
	CrashKeepAll
)

// Config describes the disks of a run; all nodes have the same kind. The zero
// value is a disk of the default size that syncs instantly and never fails.
type Config struct {
	// SectorSize is the number of bytes that are written atomically. Zero
	// means DefaultSectorSize.
	SectorSize int
	// Capacity is the size of a disk in bytes. Every file takes up whole
	// sectors, gaps included. Zero means DefaultCapacity.
	Capacity int64
	// SyncLatency is the time a sync takes.
	SyncLatency Latency
	// Bandwidth is how many bytes per second a sync writes. The disk works on
	// one sync at a time. Zero means unlimited.
	Bandwidth int64
	// Crash says what a power failure does to unsynced data.
	Crash CrashPolicy
}

func (c Config) validate() error {
	var errs []error
	between := func(name string, v, limit int64) {
		if v < 0 || v > limit {
			errs = append(errs, fmt.Errorf("%s is %d, want between 0 and %d", name, v, limit))
		}
	}
	between("SectorSize", int64(c.SectorSize), maxSectorSize)
	between("Capacity", c.Capacity, maxCapacity)
	if c.Crash > CrashKeepAll {
		errs = append(errs, fmt.Errorf("unknown Crash policy %d", c.Crash))
	}
	errs = append(errs, c.SyncLatency.Validate(), model.NotNegative("Bandwidth", c.Bandwidth))
	return errors.Join(errs...)
}

// SSD returns a disk with the sync times of a data center SSD.
func SSD() Config {
	return Config{
		SyncLatency: Latency{
			Base: 50 * time.Microsecond, Jitter: 200 * time.Microsecond,
			TailChance: 0.01, TailMean: 5 * time.Millisecond, TailMax: 50 * time.Millisecond,
		},
		Bandwidth: 500 << 20,
	}
}

// HDD returns a disk with the sync times of a spinning disk: a few
// milliseconds at best, sometimes a good part of a second.
func HDD() Config {
	return Config{
		SyncLatency: Latency{
			Base: 4 * time.Millisecond, Jitter: 8 * time.Millisecond,
			TailChance: 0.05, TailMean: 50 * time.Millisecond, TailMax: 500 * time.Millisecond,
		},
		Bandwidth: 100 << 20,
	}
}
