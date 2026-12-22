package clock

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// PPB is the drift of a clock in parts per billion: how many nanoseconds it
// gains in a second, or loses if negative.
type PPB int64

// PPM is one part per million, the usual unit for quartz clocks. A drift of
// 100 PPM is 8.6 seconds a day.
const PPM PPB = 1000

// Bounds for the drift of a clock. Faults that add up to more are clamped, so
// a clock never stops and never runs faster than twice its normal speed.
const (
	MinDrift PPB = -900_000_000
	MaxDrift PPB = 1_000_000_000
)

// maxOffset bounds offsets and jumps, which keeps wall clocks far from the
// limits of time.Duration.
const maxOffset = 100 * 365 * 24 * time.Hour

// String formats the drift in parts per million.
func (d PPB) String() string {
	abs, sign := d, "+"
	if d < 0 {
		abs, sign = -d, "-"
	}
	if abs%PPM == 0 {
		return fmt.Sprintf("%s%dppm", sign, int64(abs/PPM))
	}
	return fmt.Sprintf("%s%d.%03dppm", sign, int64(abs/PPM), int64(abs%PPM))
}

func (d PPB) validate(name string) error {
	if d < MinDrift || d > MaxDrift {
		return fmt.Errorf("%s is %v, want between %v and %v", name, d, MinDrift, MaxDrift)
	}
	return nil
}

// Setting is the state of one clock.
type Setting struct {
	// Offset is how far the wall clock is ahead at the start of the run.
	Offset time.Duration
	// Drift is how much too fast both clocks of the node run.
	Drift PPB
}

func (s Setting) validate() error {
	return errors.Join(validOffset("Offset", s.Offset), s.Drift.validate("Drift"))
}

// Config describes the clocks of a run. The zero value gives perfect clocks.
type Config struct {
	// MaxOffset bounds how wrong a wall clock is at the start: every node
	// draws a uniformly random offset in [-MaxOffset, MaxOffset].
	MaxOffset time.Duration
	// MaxDrift bounds the drift: every node draws one in
	// [-MaxDrift, MaxDrift]. It must be at most 900 million (90%).
	MaxDrift PPB
	// Fixed sets the clocks of the first nodes by hand, by node ID.
	Fixed []Setting
}

func (c Config) validate() error {
	errs := []error{validOffset("MaxOffset", c.MaxOffset)}
	if c.MaxOffset < 0 {
		errs = append(errs, fmt.Errorf("MaxOffset is negative: %v", c.MaxOffset))
	}
	if c.MaxDrift < 0 || c.MaxDrift > -MinDrift {
		errs = append(errs, fmt.Errorf("MaxDrift is %v, want between 0 and %v", c.MaxDrift, -MinDrift))
	}
	for i, s := range c.Fixed {
		if err := s.validate(); err != nil {
			errs = append(errs, fmt.Errorf("fixed clock %d: %w", i, err))
		}
	}
	return errors.Join(errs...)
}

func validOffset(name string, d time.Duration) error {
	if d < -maxOffset || d > maxOffset {
		return fmt.Errorf("%s is %v, beyond the limit of 100 years", name, d)
	}
	return nil
}

// NTP returns the clocks of machines that synchronise over the network: a few
// milliseconds apart, with the drift of ordinary quartz.
func NTP() Config { return Config{MaxOffset: 10 * time.Millisecond, MaxDrift: 50 * PPM} }

// Hostile returns clocks that no protocol should rely on: seconds apart and
// running up to 5% fast or slow.
func Hostile() Config { return Config{MaxOffset: 5 * time.Second, MaxDrift: 50_000 * PPM} }

// clock is the state of one node's clocks. Since the moment from, both have
// advanced at the rate given by drift.
type clock struct {
	Setting
	from   time.Duration // true time
	local  time.Duration // monotonic clock at that time
	drift  PPB           // with faults applied
	offset time.Duration // of the wall clock from the monotonic one, with faults applied
	step   time.Duration // correction of the wall clock by Synchronize
}

// Clocks are the clocks of one run. Its methods may be called from harness
// code at any time during the run.
type Clocks struct {
	cfg    Config
	r      *rng.Rand
	sim    *sim.Sim
	nodes  []*clock
	faults []activeFault
}

var (
	_ sim.Clock    = (*Clocks)(nil)
	_ sim.Attacher = (*Clocks)(nil)
)

// New checks cfg and returns a factory for sim.Config.Clock. [Of] gets the
// clocks back from a run.
func New(cfg Config) (sim.ClockFactory, error) {
	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("clock: %w", err)
	}
	cfg.Fixed = slices.Clone(cfg.Fixed)
	return func(r *rng.Rand) sim.Clock { return &Clocks{cfg: cfg, r: r} }, nil
}

// Of returns the Clocks of a run, or false if the run uses other clocks.
func Of(s *sim.Sim) (*Clocks, bool) {
	c, ok := s.Clock().(*Clocks)
	return c, ok
}

// Attach implements sim.Attacher.
func (c *Clocks) Attach(s *sim.Sim) { c.sim = s }

// node returns the clock of a node, which starts at true time zero however
// late the node is added. A fault that was active when the node was added
// counts as if it had always been there, so that nothing depends on when the
// clock is first read.
func (c *Clocks) node(id sim.NodeID) *clock {
	for int(id) >= len(c.nodes) {
		c.nodes = append(c.nodes, nil)
	}
	k := c.nodes[id]
	if k == nil {
		k = &clock{}
		if int(id) < len(c.cfg.Fixed) {
			k.Setting = c.cfg.Fixed[id]
		} else {
			r := c.r.Fork(fmt.Sprintf("node/%d", int(id)))
			k.Offset = r.Duration(-c.cfg.MaxOffset, c.cfg.MaxOffset)
			k.Drift = PPB(r.Duration(-time.Duration(c.cfg.MaxDrift), time.Duration(c.cfg.MaxDrift)))
		}
		k.drift, k.offset = c.effective(id, k)
		c.nodes[id] = k
	}
	return k
}

// effective returns drift and offset of a clock under the active faults.
func (c *Clocks) effective(id sim.NodeID, k *clock) (PPB, time.Duration) {
	drift, offset := k.Drift, model.AddTime(k.Offset, k.step)
	for i := range c.faults {
		if f := &c.faults[i]; f.covers(id) {
			drift += f.Drift // cannot overflow: every term is bounded
			offset = model.AddTime(offset, f.Jump)
		}
	}
	return min(max(drift, MinDrift), MaxDrift), offset
}

// apply brings a clock in line with the active faults.
func (c *Clocks) apply(id sim.NodeID, k *clock) {
	drift, offset := c.effective(id, k)
	k.offset = offset
	if drift == k.drift {
		return
	}
	now := c.sim.Now()
	k.local, k.from, k.drift = k.now(now), now, drift
	c.sim.ClockChanged(id)
}

// now returns the monotonic clock at a true time not before k.from.
func (k *clock) now(at time.Duration) time.Duration {
	return model.AddTime(k.local, scale(at-k.from, k.drift))
}

// Now implements sim.Clock.
func (c *Clocks) Now(id sim.NodeID, at time.Duration) time.Duration { return c.node(id).now(at) }

// Wall implements sim.Clock.
func (c *Clocks) Wall(id sim.NodeID, at time.Duration) time.Time {
	k := c.node(id)
	return sim.Epoch.Add(model.AddTime(k.now(at), k.offset))
}

// When implements sim.Clock.
func (c *Clocks) When(id sim.NodeID, at, local time.Duration) time.Duration {
	k := c.node(id)
	return max(at, model.AddTime(k.from, unscale(local-k.local, k.drift)))
}

// Drift returns the current drift of a node's clocks, faults included.
func (c *Clocks) Drift(id sim.NodeID) PPB { return c.node(id).drift }

// Error returns how far the wall clock of a node is ahead of the true time
// right now.
func (c *Clocks) Error(id sim.NodeID) time.Duration {
	now := c.sim.Now()
	return c.Wall(id, now).Sub(sim.Epoch.Add(now))
}

// Synchronize steps the wall clock of a node to the true time, as a time
// server would. Jumps of active faults stay on top. The clock drifts away
// again from there.
func (c *Clocks) Synchronize(id sim.NodeID) {
	k, now := c.node(id), c.sim.Now()
	// After this, local + Offset + step is the true time.
	k.step = model.AddTime(now-k.now(now), -k.Offset)
	c.apply(id, k)
}

const billion = 1_000_000_000

// scale returns how far a clock with the given drift advances in d, rounded
// down.
func scale(d time.Duration, drift PPB) time.Duration {
	if drift == 0 || d <= 0 {
		return max(d, 0)
	}
	hi, lo := bits.Mul64(uint64(d), uint64(billion+drift))
	return quotient(hi, lo, billion)
}

// unscale returns the shortest time in which a clock with the given drift
// advances by local or more.
func unscale(local time.Duration, drift PPB) time.Duration {
	if drift == 0 || local <= 0 {
		return max(local, 0)
	}
	rate := uint64(billion + drift)
	hi, lo := bits.Mul64(uint64(local), billion)
	lo, carry := bits.Add64(lo, rate-1, 0) // round up
	return quotient(hi+carry, lo, rate)
}

// quotient returns hi:lo / y, saturating.
func quotient(hi, lo, y uint64) time.Duration {
	if hi >= y {
		return math.MaxInt64
	}
	q, _ := bits.Div64(hi, lo, y)
	return time.Duration(min(q, math.MaxInt64))
}
