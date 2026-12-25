package fault

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// DefaultMaxFaults is the MaxFaults of a Profile that does not set it.
const DefaultMaxFaults = 6

// maxPerKind bounds the length of a plan.
const maxPerKind = 1000

// Profile says what [Generate] may draw.
type Profile struct {
	// Nodes are the nodes that suffer: usually the servers. [Unleash] takes all
	// nodes that are not in Clients if this is empty.
	Nodes []sim.NodeID
	// Clients are nodes that never fail themselves, but whose links do. In a
	// partition each client ends up on either side, or sees both.
	Clients []sim.NodeID

	// Start is when the first fault may begin, End when the plan heals.
	Start, End time.Duration

	// Kinds are the kinds of fault to draw from. Nil means [Kinds] for Generate,
	// and [Supported] for Unleash.
	Kinds []Kind
	// Steady uses all of Kinds in every plan. Otherwise each plan uses each
	// kind with probability 1/2.
	Steady bool
	// MaxFaults is the largest average number of faults per kind. Each plan
	// draws its own average for each kind, from 1 to MaxFaults. Zero means
	// DefaultMaxFaults.
	MaxFaults int

	// MaxDown is how many nodes may be crashed, killed, shut down or paused at the same
	// time. Zero means that there is no limit. [Minority] keeps a majority
	// running.
	MaxDown int
	// MaxDamaged is how many nodes may suffer from the kinds that destroy
	// durable data silently. Each plan picks them once, because data that is
	// damaged now hurts later too. Zero means a minority of Nodes.
	MaxDamaged int
	// Aftershocks is the probability that a crash or kill is followed by a
	// crash of the same nodes soon after they are back. Some mistakes need
	// that: a program that recovers wrongly shows it only if it stops again
	// before it has written anything new. Nodes that fail independently almost
	// never do that. Without [Crash] among Kinds, the second one is a kill.
	Aftershocks float64
}

// Minority returns the largest number of nodes that is less than half of n, so
// that the others still form a majority.
func Minority(n int) int { return max(n-1, 0) / 2 }

func (p *Profile) validate() error {
	var errs []error
	add := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	if len(p.Nodes) == 0 {
		add("Nodes is empty")
	}
	all := p.participants()
	for i, id := range all {
		if id < 0 {
			add("negative node %d", int(id))
		}
		if slices.Contains(all[:i], id) {
			add("node %v is listed twice", id)
		}
	}
	if p.Start < 0 || p.End <= p.Start {
		add("faults from %v to %v: want 0 <= Start < End", p.Start, p.End)
	}
	if p.MaxFaults < 0 || p.MaxFaults > maxPerKind {
		add("MaxFaults is %d, want between 0 and %d", p.MaxFaults, maxPerKind)
	}
	errs = append(errs, model.NotNegative("MaxDown", int64(p.MaxDown)), model.NotNegative("MaxDamaged", int64(p.MaxDamaged)))
	if !(p.Aftershocks >= 0 && p.Aftershocks <= 1) { // also catches NaN
		add("Aftershocks is %v, want a probability", p.Aftershocks)
	}
	for i, k := range p.Kinds {
		info, ok := lookup(k)
		switch {
		case !ok:
			add("unknown kind %q", k)
		case slices.Contains(p.Kinds[:i], k):
			add("kind %q is listed twice", k)
		case info.damages && p.maxDamaged() == 0:
			add("kind %q destroys data, which %d nodes cannot survive; set MaxDamaged to do it anyway", k, len(p.Nodes))
		}
	}
	return errors.Join(errs...)
}

func (p *Profile) participants() []sim.NodeID { return slices.Concat(p.Nodes, p.Clients) }

func (p *Profile) maxDamaged() int {
	if p.MaxDamaged > 0 {
		return min(p.MaxDamaged, len(p.Nodes))
	}
	return Minority(len(p.Nodes))
}

// Generate draws a plan. The plan depends on the seed and the profile alone.
//
// Every kind has its own random stream, so taking one out of the profile
// leaves the faults of the others as they were. The one exception is MaxDown,
// which crashes, kills, shutdowns and pauses share: without the one, there may be room for
// more of the other.
func Generate(seed uint64, p Profile) (Plan, error) {
	if err := p.validate(); err != nil {
		return Plan{}, fmt.Errorf("fault: profile: %w", err)
	}
	if p.Kinds == nil {
		p.Kinds = Kinds()
	}
	if p.MaxFaults == 0 {
		p.MaxFaults = DefaultMaxFaults
	}
	root := rng.New(seed).Fork("fault")
	damaged := pickSome(root.Fork("damaged"), p.Nodes, p.maxDamaged())

	plan := Plan{Heal: p.End}
	for _, info := range kinds {
		if !slices.Contains(p.Kinds, info.kind) {
			continue
		}
		r := root.Fork("kind/" + string(info.kind))
		if on := r.Chance(0.5); !on && !p.Steady {
			continue
		}
		if info.kind == RarePaths {
			plan.Buggify = &sim.Buggify{Activate: 0.25, Fire: rng.Pick(r, []float64{0.05, 0.25, 0.5})}
			continue
		}
		g := &generator{r: r, p: &p, targets: p.Nodes}
		if info.damages {
			g.targets = damaged
		}
		plan.Faults = append(plan.Faults, g.faults(info)...)
	}
	plan.Faults = append(plan.Faults, aftershocks(root.Fork("aftershocks"), &p, plan.Faults)...)
	slices.SortStableFunc(plan.Faults, func(a, b Fault) int { return cmp.Compare(a.At, b.At) })
	if p.MaxDown > 0 {
		plan.Faults = limitDown(plan.Faults, p.MaxDown)
	}
	for i := range plan.Faults {
		slices.Sort(plan.Faults[i].processes())
	}
	return plan, nil
}

// Unleash draws a plan from the seed of a run and applies it. It fills in the
// Nodes and Kinds of the profile if they are empty, so add all nodes first.
func Unleash(s *sim.Sim, p Profile) (Plan, error) {
	if len(p.Nodes) == 0 {
		p.Nodes = slices.DeleteFunc(s.Nodes(), func(id sim.NodeID) bool { return slices.Contains(p.Clients, id) })
	}
	if p.Kinds == nil {
		p.Kinds = Supported(s)
	}
	plan, err := Generate(s.Seed(), p)
	if err != nil {
		return Plan{}, err
	}
	return plan, plan.Apply(s)
}

// generator draws the faults of one kind.
type generator struct {
	r       *rng.Rand
	p       *Profile
	targets []sim.NodeID // nodes that may suffer
}

// faults draws all faults of a kind. They arrive as a Poisson process.
func (g *generator) faults(info kindInfo) []Fault {
	window := g.p.End - g.p.Start
	gap := max(window/time.Duration(g.r.IntRange(1, g.p.MaxFaults)), 1)
	lasts := g.r.Duration(window/100, window/4)
	var list []Fault
	at := g.p.Start
	for len(list) < maxPerKind {
		at = model.AddTime(at, g.r.ExpDuration(gap, 0))
		if at >= g.p.End {
			break
		}
		f := Fault{At: at, For: max(g.r.ExpDuration(lasts, 0), 1)}
		if f.For >= g.p.End-at {
			f.For = 0 // the healing ends it
		}
		if !info.draw(g, &f) {
			break
		}
		switch {
		case f.Net != nil:
			f.Net.Name = string(info.kind)
		case f.Clock != nil:
			f.Clock.Name = string(info.kind)
		case f.Disk != nil:
			f.Disk.Name = string(info.kind)
		}
		list = append(list, f)
		if len(f.Stop) > 0 && g.r.Chance(0.5) {
			list = append(list, g.rolling(&list[len(list)-1])...)
		}
	}
	return list
}

// shutdown draws a fault that asks nodes to end. Whoever does that waits for a
// while before the kill, so it lasts longer than other faults.
func (g *generator) shutdown(f *Fault) bool {
	f.Stop = g.victims()
	if f.For > 0 {
		f.For = model.AddTime(f.For, (g.p.End-g.p.Start)/20)
		if f.For >= g.p.End-f.At {
			f.For = 0
		}
	}
	return true
}

// rolling turns the shutdown of some nodes into that of one, and returns those of
// all others, one soon after the other. That is how a cluster gets a new version,
// and hard on programs that need some time after a restart until they are of use to
// the others again.
func (g *generator) rolling(first *Fault) []Fault {
	others := slices.DeleteFunc(slices.Clone(g.targets), func(id sim.NodeID) bool { return id == first.Stop[0] })
	order := slices.Concat(first.Stop[:1], shuffled(g.r, others))
	first.Stop = order[:1:1]
	var list []Fault
	last := *first
	for _, id := range order[1:] {
		if last.For == 0 {
			break // it is down until the end
		}
		// Later than the one before, or the restart of that would not be over.
		last.At = model.AddTime(model.AddTime(last.At+last.For, 1), g.r.ExpDuration((g.p.End-g.p.Start)/50, 0))
		if last.At >= g.p.End {
			break
		}
		if last.For >= g.p.End-last.At {
			last.For = 0
		}
		last.Stop = []sim.NodeID{id}
		list = append(list, last)
	}
	return list
}

// aftershocks returns the crashes that follow the stops among faults.
func aftershocks(r *rng.Rand, p *Profile, faults []Fault) []Fault {
	if p.Aftershocks == 0 {
		return nil
	}
	window := p.End - p.Start
	var list []Fault
	for _, f := range faults {
		nodes := slices.Concat(f.Crash, f.Kill)
		if len(nodes) == 0 || f.For == 0 || !r.Chance(p.Aftershocks) {
			continue
		}
		again := Fault{At: model.AddTime(f.At+f.For, r.ExpDuration(window/30, 0)), For: max(r.ExpDuration(window/50, 0), 1)}
		if again.At >= p.End {
			continue
		}
		if again.For >= p.End-again.At {
			again.For = 0
		}
		if slices.Contains(p.Kinds, Crash) {
			again.Crash = nodes
		} else {
			again.Kill = nodes
		}
		list = append(list, again)
	}
	return list
}

// pickSome returns n random elements of ids, sorted.
func pickSome(r *rng.Rand, ids []sim.NodeID, n int) []sim.NodeID {
	return sorted(shuffled(r, ids)[:n])
}

func shuffled(r *rng.Rand, ids []sim.NodeID) []sim.NodeID {
	ids = slices.Clone(ids)
	r.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	return ids
}

// victims picks the nodes for one fault: mostly one, sometimes several,
// sometimes all. They come in random order, so that a limit does not favour low
// IDs.
func (g *generator) victims() []sim.NodeID {
	n := 1
	switch g.r.Intn(10) {
	case 0:
		n = len(g.targets)
	case 1, 2:
		n = g.r.IntRange(1, len(g.targets))
	}
	return shuffled(g.r, g.targets)[:n]
}

func sorted(ids []sim.NodeID) []sim.NodeID {
	slices.Sort(ids)
	return ids
}

func disks(effect func(r *rng.Rand, f *disk.Fault)) func(*generator, *Fault) bool {
	return func(g *generator, f *Fault) bool {
		f.Disk = &disk.Fault{Nodes: sorted(g.victims())}
		effect(g.r, f.Disk)
		return true
	}
}

// links draws a fault that makes some links worse: all, those of one node, or a
// single one.
func links(effect func(r *rng.Rand, f *net.Fault)) func(*generator, *Fault) bool {
	return func(g *generator, f *Fault) bool {
		all := g.p.participants()
		if len(all) < 2 {
			return false
		}
		f.Net = &net.Fault{}
		switch g.r.Intn(3) {
		case 0:
			f.Net.Everywhere = true
		case 1:
			f.Net.Links = net.Isolate(rng.Pick(g.r, g.targets), all)
		case 2:
			pair := shuffled(g.r, all)[:2]
			f.Net.Links = []net.Link{{From: pair[0], To: pair[1]}}
		}
		effect(g.r, f.Net)
		return true
	}
}

// sides splits the nodes in two. Clients join a side or neither. If there are
// too few nodes to split, clients count as nodes.
func (g *generator) sides() (a, b []sim.NodeID, ok bool) {
	nodes, clients := g.p.Nodes, g.p.Clients
	if len(nodes) < 2 {
		nodes, clients = g.p.participants(), nil
	}
	if len(nodes) < 2 {
		return nil, nil, false
	}
	nodes = shuffled(g.r, nodes)
	k := g.r.IntRange(1, len(nodes)-1)
	a, b = nodes[:k:k], nodes[k:]
	for _, c := range clients {
		switch g.r.Intn(3) {
		case 0:
			a = append(a, c)
		case 1:
			b = append(b, c)
		}
	}
	return a, b, true
}

func (g *generator) partition(f *Fault) bool {
	a, b, ok := g.sides()
	if !ok {
		return false
	}
	var cut []net.Link
	switch g.r.Intn(6) {
	case 0:
		cut = net.Isolate(rng.Pick(g.r, g.targets), g.p.participants())
	case 1:
		nodes := shuffled(g.r, g.p.Nodes)
		if len(nodes) >= 3 {
			middle := g.r.IntRange(1, len(nodes)-2)
			cut = net.Bridge(nodes[:middle], nodes[middle], nodes[middle+1:])
		}
	case 2:
		cut = net.Ring(shuffled(g.r, g.p.Nodes))
	}
	if len(cut) == 0 { // most of the time, and whenever a shape needs more nodes
		cut = net.Split(a, b)
	}
	f.Net = &net.Fault{Links: cut, Block: true, SpareInFlight: g.r.Chance(0.25)}
	return true
}

func (g *generator) oneWay(f *Fault) bool {
	a, b, ok := g.sides()
	if !ok {
		return false
	}
	f.Net = &net.Fault{Links: net.OneWay(a, b), Block: true, SpareInFlight: g.r.Chance(0.25)}
	return true
}

// limitDown takes nodes out of faults that would stop more than limit nodes at
// the same time, and drops faults that have no nodes left. faults is sorted by
// time.
func limitDown(faults []Fault, limit int) []Fault {
	type hold struct {
		node  sim.NodeID
		until time.Duration
	}
	var holds []hold
	kept := faults[:0]
	for _, f := range faults {
		if len(f.processes()) == 0 {
			kept = append(kept, f)
			continue
		}
		// Faults are in order of time, so whatever overlaps this one is in force
		// when it begins. A node that is back at this very moment still counts,
		// because it has yet to boot.
		holds = slices.DeleteFunc(holds, func(h hold) bool { return h.until < f.At })
		until := model.AddTime(f.At, f.For)
		if f.For == 0 {
			until = 1<<63 - 1
		}
		var allowed []sim.NodeID
		for _, id := range f.processes() {
			var others []sim.NodeID
			for _, h := range holds {
				if h.node != id && !slices.Contains(others, h.node) {
					others = append(others, h.node)
				}
			}
			if len(others) < limit {
				allowed = append(allowed, id)
				holds = append(holds, hold{id, until})
			}
		}
		if len(allowed) == 0 {
			continue
		}
		switch {
		case f.Crash != nil:
			f.Crash = allowed
		case f.Kill != nil:
			f.Kill = allowed
		case f.Stop != nil:
			f.Stop = allowed
		default:
			f.Pause = allowed
		}
		kept = append(kept, f)
	}
	return kept
}
