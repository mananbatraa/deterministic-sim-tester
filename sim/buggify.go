package sim

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// Buggify switches on the places in the code under test that call
// [Context.Buggify]. The idea is FoundationDB's: a program knows best which of
// its own rare paths are worth taking more often, such as a batch of one, a
// timeout that goes off early or a cache that is always full.
//
// Each run uses only some of the points. If all of them misbehaved in every
// run, some would hide what others provoke.
type Buggify struct {
	// Activate is the probability that a point is active in the run.
	Activate float64
	// Fire is the probability that an active point answers true, each time it
	// is asked.
	Fire float64
	// Only, if not empty, lists the active points by name, and Activate is
	// ignored. Listing the points that were active in a run gives the same run
	// again.
	Only []string
}

// Validate checks the fields of b.
func (b Buggify) Validate() error {
	errs := []error{
		model.Probability("Activate", b.Activate),
		model.Probability("Fire", b.Fire),
	}
	if slices.Contains(b.Only, "") {
		errs = append(errs, errors.New("the list Only contains an empty name"))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("sim: buggify: %w", err)
	}
	return nil
}

// BuggifyPoint describes one place that called [Context.Buggify] while Buggify
// was enabled.
type BuggifyPoint struct {
	// Name is the argument of the calls.
	Name string
	// Active reports whether the run uses the point.
	Active bool
	// Asked counts the calls, Fired those that returned true.
	Asked, Fired uint64
}

type buggifyPoint struct {
	BuggifyPoint
	roll  float64     // the point is active if this is below Activate
	nodes []*rng.Rand // one stream per node, created on first use
}

// EnableBuggify turns on Buggify from now on. It replaces earlier settings.
func (s *Sim) EnableBuggify(b Buggify) error {
	if err := b.Validate(); err != nil {
		return err
	}
	b.Only = slices.Clone(b.Only)
	s.buggify = &b
	for i := range s.points {
		s.points[i].Active = b.activates(&s.points[i])
	}
	return nil
}

// DisableBuggify turns Buggify off: every call returns false from now on.
func (s *Sim) DisableBuggify() { s.buggify = nil }

// BuggifyPoints returns the points that were asked while Buggify was enabled,
// sorted by name.
func (s *Sim) BuggifyPoints() []BuggifyPoint {
	points := make([]BuggifyPoint, len(s.points))
	for i := range s.points {
		points[i] = s.points[i].BuggifyPoint
	}
	return points
}

func (b *Buggify) activates(p *buggifyPoint) bool {
	if len(b.Only) > 0 {
		return slices.Contains(b.Only, p.Name)
	}
	return p.roll < b.Activate
}

// buggifyPoint returns the point with the given name.
func (s *Sim) buggifyPoint(name string) *buggifyPoint {
	i, ok := slices.BinarySearchFunc(s.points, name, func(p buggifyPoint, name string) int {
		return strings.Compare(p.Name, name)
	})
	if !ok {
		p := buggifyPoint{BuggifyPoint: BuggifyPoint{Name: name}}
		// Drawn even if Only decides, so that a run in which the active points
		// were drawn has the same hash as one in which they are listed.
		p.roll = s.newStream("buggify/active/" + name).Float64()
		p.Active = s.buggify.activates(&p)
		s.points = slices.Insert(s.points, i, p)
	}
	return &s.points[i]
}

func (c *nodeCtx) Buggify(name string) bool {
	s := c.s
	if !c.usable("Buggify") || s.buggify == nil {
		return false
	}
	if name == "" {
		s.misuse(c.n.id, "Buggify called with an empty name")
		return false
	}
	p := s.buggifyPoint(name)
	p.Asked++
	if !p.Active {
		return false
	}
	// A stream per point and node: how often one node asks does not change
	// what happens on another.
	id := int(c.n.id)
	for id >= len(p.nodes) {
		p.nodes = append(p.nodes, nil)
	}
	if p.nodes[id] == nil {
		p.nodes[id] = s.newStream("buggify/" + strconv.Itoa(id) + "/" + name)
	}
	if !p.nodes[id].Chance(s.buggify.Fire) {
		return false
	}
	p.Fired++
	s.emitNode(c.n, trace.Event{Kind: trace.KindBuggify, Name: name})
	return true
}
