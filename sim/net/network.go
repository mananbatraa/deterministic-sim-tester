package net

import (
	"fmt"
	"math"
	"math/bits"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// LinkStats counts what happened to the packets of a link.
type LinkStats struct {
	// Packets counts packets handed to the link.
	Packets uint64
	// Blocked counts packets sent into a cut link, CutInFlight copies that a
	// cut caught on the way.
	Blocked, CutInFlight uint64
	// Overflowed counts packets dropped because the queue was full.
	Overflowed uint64
	// Lost counts packets lost at random, in bursts or otherwise.
	Lost uint64
	// Duplicated counts packets that were delivered twice, Reordered packets
	// that were held up on purpose.
	Duplicated, Reordered uint64
}

func (s *LinkStats) add(o LinkStats) {
	s.Packets += o.Packets
	s.Blocked += o.Blocked
	s.CutInFlight += o.CutInFlight
	s.Overflowed += o.Overflowed
	s.Lost += o.Lost
	s.Duplicated += o.Duplicated
	s.Reordered += o.Reordered
}

// condition is how a link behaves right now: its configuration with the active
// faults applied.
type condition struct {
	LinkConfig
	blocked string // why packets cannot be sent, or ""
	cut     string // why packets on the way do not arrive, or ""
}

type link struct {
	id    Link
	r     *rng.Rand
	base  LinkConfig
	epoch uint64 // n.epoch when cond was computed
	cond  condition

	bad       bool          // in a loss burst
	busyUntil time.Duration // when the sender has pushed out all queued packets
	last      time.Duration // arrival of the last packet that keeps its order
	stats     LinkStats
}

// Network is the simulated network of one run. Its methods may be called from
// harness code at any time during the run.
type Network struct {
	cfg    Config
	r      *rng.Rand
	sim    *sim.Sim
	links  [][]*link // by sender, then receiver; nil until first used
	faults []activeFault
	epoch  uint64
}

var (
	_ sim.Network  = (*Network)(nil)
	_ sim.Admitter = (*Network)(nil)
	_ sim.Attacher = (*Network)(nil)
)

// New checks cfg and returns a factory for sim.Config.Network. [Of] gets the
// network back from a run.
func New(cfg Config) (sim.NetworkFactory, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	// The caller may reuse its slices, and the factory may run many times.
	cfg.Overrides = slices.Clone(cfg.Overrides)
	for i := range cfg.Overrides {
		cfg.Overrides[i].Links = slices.Clone(cfg.Overrides[i].Links)
	}
	return func(r *rng.Rand) sim.Network { return &Network{cfg: cfg, r: r, epoch: 1} }, nil
}

// Of returns the Network of a run, or false if the run uses another kind.
func Of(s *sim.Sim) (*Network, bool) {
	n, ok := s.Network().(*Network)
	return n, ok
}

// Attach implements sim.Attacher.
func (n *Network) Attach(s *sim.Sim) { n.sim = s }

// LinkStats returns the counters of one link.
func (n *Network) LinkStats(l Link) LinkStats {
	if l.From < 0 || l.To < 0 || int(l.From) >= len(n.links) || int(l.To) >= len(n.links[l.From]) || n.links[l.From][l.To] == nil {
		return LinkStats{}
	}
	return n.links[l.From][l.To].stats
}

// Stats returns the counters of all links added up.
func (n *Network) Stats() LinkStats {
	var total LinkStats
	for _, row := range n.links {
		for _, l := range row {
			if l != nil {
				total.add(l.stats)
			}
		}
	}
	return total
}

// Connected reports whether a packet sent over l right now would face no cut.
func (n *Network) Connected(l Link) bool {
	for i := range n.faults {
		if n.faults[i].Block && n.faults[i].covers(l) {
			return false
		}
	}
	return true
}

func (f *Fault) covers(l Link) bool {
	if f.Everywhere {
		return true
	}
	_, ok := slices.BinarySearchFunc(f.Links, l, compareLinks)
	return ok
}

// link returns the state of a link, up to date with the active faults.
func (n *Network) link(id Link) *link {
	for int(id.From) >= len(n.links) {
		n.links = append(n.links, nil)
	}
	row := n.links[id.From]
	for int(id.To) >= len(row) {
		row = append(row, nil)
	}
	n.links[id.From] = row
	l := row[id.To]
	if l == nil {
		l = &link{id: id, r: n.r.Fork(fmt.Sprintf("link/%d/%d", int(id.From), int(id.To))), base: n.cfg.Default}
		for _, o := range n.cfg.Overrides {
			if slices.Contains(o.Links, id) {
				l.base = o.Config
			}
		}
		row[id.To] = l
	}
	if l.epoch != n.epoch {
		l.epoch = n.epoch
		l.cond = condition{LinkConfig: l.base}
		for i := range n.faults {
			if n.faults[i].covers(id) {
				n.faults[i].applyTo(&l.cond)
			}
		}
		if l.cond.ReorderDelay == 0 {
			l.cond.ReorderDelay = DefaultReorderDelay
		}
	}
	return l
}

// The random values of one packet. Every packet draws all of them, needed or
// not; see the package comment.
const (
	diceBurst = iota
	diceBurstLoss
	diceLoss
	diceDuplicate
	diceReorder
	diceReorderDelay
	diceLatency                                 // latencyDice values for the first copy
	diceCopyLatency = diceLatency + latencyDice // and for the second
	diceCount       = diceCopyLatency + latencyDice

	latencyDice = 3
)

// Route implements sim.Network.
func (n *Network) Route(p sim.Packet, buf []time.Duration) ([]time.Duration, string) {
	l := n.link(Link{p.From, p.To})
	c := &l.cond
	var dice [diceCount]uint64
	for i := range dice {
		dice[i] = l.r.Uint64()
	}
	l.stats.Packets++

	// The weather changes with every packet, even one that never gets to see
	// it because the link is cut.
	if l.bad {
		l.bad = !chance(dice[diceBurst], c.Burst.Exit)
	} else {
		l.bad = chance(dice[diceBurst], c.Burst.Enter)
	}
	if c.blocked != "" {
		l.stats.Blocked++
		return buf, c.blocked
	}

	now := p.SentAt
	depart := now
	if c.Bandwidth > 0 {
		start := max(now, l.busyUntil)
		if c.QueueLimit > 0 && start-now > c.QueueLimit {
			l.stats.Overflowed++
			return buf, "queue full"
		}
		depart = addTime(start, transmission(uint64(p.Size), c.Bandwidth))
		l.busyUntil = depart
	}

	if l.bad && chance(dice[diceBurstLoss], c.Burst.Loss) {
		l.stats.Lost++
		return buf, "lost in a burst"
	}
	if chance(dice[diceLoss], c.Loss) {
		l.stats.Lost++
		return buf, "lost at random"
	}

	arrive := addTime(depart, c.Latency.sample(dice[diceLatency:]))
	if c.Ordered {
		arrive = max(arrive, l.last)
	}
	if chance(dice[diceReorder], c.Reorder) {
		l.stats.Reordered++
		arrive = addTime(arrive, uniform(dice[diceReorderDelay], c.ReorderDelay))
	} else if c.Ordered {
		l.last = arrive
	}
	buf = append(buf, arrive-now)
	if chance(dice[diceDuplicate], c.Duplicate) {
		l.stats.Duplicated++
		buf = append(buf, addTime(arrive, c.Latency.sample(dice[diceCopyLatency:]))-now)
	}
	return buf, ""
}

// Admit implements sim.Admitter: it loses packets that arrive over a link that
// has been cut since they were sent.
func (n *Network) Admit(p sim.Packet) (ok bool, reason string) {
	if len(n.faults) == 0 {
		return true, ""
	}
	l := n.link(Link{p.From, p.To})
	if l.cond.cut == "" {
		return true, ""
	}
	l.stats.CutInFlight++
	return false, l.cond.cut
}

// sample turns latencyDice random values into a travel time.
func (l *Latency) sample(dice []uint64) time.Duration {
	d := addTime(l.Base, uniform(dice[0], l.Jitter))
	if chance(dice[1], l.TailChance) {
		d = addTime(d, rng.Exp(dice[2], l.TailMean, l.TailMax))
	}
	return d
}

// chance maps random bits to true with probability p.
func chance(v uint64, p float64) bool { return float64(v>>11)/(1<<53) < p }

// uniform maps random bits to a duration in [0, d].
func uniform(v uint64, d time.Duration) time.Duration {
	hi, _ := bits.Mul64(v, uint64(d)+1)
	return time.Duration(hi)
}

// transmission returns how long a link with the given bandwidth takes to push
// out size bytes, rounded up.
func transmission(size uint64, bandwidth int64) time.Duration {
	hi, lo := bits.Mul64(size, uint64(time.Second))
	bw := uint64(bandwidth)
	if hi >= bw {
		return math.MaxInt64
	}
	q, rem := bits.Div64(hi, lo, bw)
	if rem > 0 {
		q++
	}
	if q > math.MaxInt64 {
		return math.MaxInt64
	}
	return time.Duration(q)
}
