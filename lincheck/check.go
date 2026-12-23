package lincheck

import (
	"cmp"
	"errors"
	"fmt"
	"slices"

	"github.com/mananbatraa/deterministic-sim-tester/history"
)

// Verdict is the answer of a check.
type Verdict uint8

// Verdicts.
const (
	// Unknown: the budget ran out before there was an answer.
	Unknown Verdict = iota
	// Linearizable: there is an order that explains the history.
	Linearizable
	// Illegal: no order explains the history.
	Illegal
)

// String returns the verdict's name.
func (v Verdict) String() string {
	switch v {
	case Linearizable:
		return "linearizable"
	case Illegal:
		return "not linearizable"
	default:
		return "unknown"
	}
}

// DefaultMaxSteps is the budget of a check that sets none.
const DefaultMaxSteps = 2_000_000

// Options control a check. The zero value is usable.
type Options struct {
	// MaxSteps bounds the search for each key. A step looks at one operation in
	// one state. The search also remembers at most one state per step, so this
	// bounds memory as well. Zero means DefaultMaxSteps. Explaining a violation
	// repeats the search on parts of the history, each with the same budget.
	MaxSteps int
}

// Result is the outcome of a check.
type Result struct {
	// Verdict is Illegal if any part is, else Unknown if any part is.
	Verdict Verdict
	// Parts are the results for each key, sorted by key. A model that is checked
	// whole has one part.
	Parts []Part
}

// Part is the result for the operations on one key.
type Part struct {
	// Key is the key, or empty for a model that is checked whole.
	Key string
	// Verdict is the answer for these operations alone.
	Verdict Verdict
	// Order explains a linearizable part: the IDs of the operations in an order
	// in which a single copy gives the same replies. An operation with an unknown
	// outcome is left out if it need not have taken effect.
	Order []int
	// Counterexample explains an illegal part.
	Counterexample *Counterexample
	// Steps is how much of the budget the search used, without the explanation.
	Steps int
}

// Counterexample returns the explanation of the violation that shows first in
// the history, or nil if there is none.
func (r Result) Counterexample() *Counterexample {
	var first *Counterexample
	for i := range r.Parts {
		c := r.Parts[i].Counterexample
		if c != nil && (first == nil || c.Culprit.Return.Pos < first.Culprit.Return.Pos) {
			first = c
		}
	}
	return first
}

// ErrBudget is wrapped by the error of a result that is unknown.
var ErrBudget = errors.New("lincheck: the search ran out of steps")

// Err returns nil if the history is linearizable, a *Counterexample if it is
// not, and an error that wraps ErrBudget if that is unknown.
func (r Result) Err() error {
	switch r.Verdict {
	case Linearizable:
		return nil
	case Illegal:
		return r.Counterexample()
	}
	for _, p := range r.Parts {
		if p.Verdict == Unknown {
			return fmt.Errorf("%w: key %q, %d steps", ErrBudget, p.Key, p.Steps)
		}
	}
	return ErrBudget
}

// Check decides whether a history is linearizable. An error means that the
// question makes no sense: the history is not valid, or it has actions that the
// model does not know.
func Check(m Model, h history.History, o Options) (Result, error) {
	if m.Init == nil {
		return Result{}, fmt.Errorf("lincheck: model %q has no Init", m.Name)
	}
	if o.MaxSteps < 0 {
		return Result{}, fmt.Errorf("lincheck: MaxSteps is %d", o.MaxSteps)
	}
	if o.MaxSteps == 0 {
		o.MaxSteps = DefaultMaxSteps
	}
	if err := h.Validate(); err != nil {
		return Result{}, fmt.Errorf("lincheck: %w", err)
	}

	index := map[string]int{}
	var keys []string
	var parts [][]*history.Op
	for i := range h {
		op := &h[i]
		if !slices.Contains(m.Actions, op.Call.Do) {
			return Result{}, fmt.Errorf("lincheck: a %s cannot %q (operation %d)", m.Name, op.Call.Do, i)
		}
		key := op.Call.Key
		if m.Whole {
			key = ""
		}
		at, ok := index[key]
		if !ok {
			at = len(parts)
			index[key] = at
			keys, parts = append(keys, key), append(parts, nil)
		}
		parts[at] = append(parts[at], op)
	}

	res := Result{Verdict: Linearizable, Parts: make([]Part, len(parts))}
	for i, ops := range parts {
		p := checkPart(m, ops, o.MaxSteps)
		p.Key = keys[i]
		if p.Counterexample != nil {
			p.Counterexample.Key = p.Key
		}
		res.Parts[i] = p
		if p.Verdict == Illegal || p.Verdict == Unknown && res.Verdict != Illegal {
			res.Verdict = p.Verdict
		}
	}
	slices.SortFunc(res.Parts, func(a, b Part) int { return cmp.Compare(a.Key, b.Key) })
	return res, nil
}

func checkPart(m Model, ops []*history.Op, maxSteps int) Part {
	s := newSearch(m.Init(), ops, noLimit, maxSteps)
	p := Part{Verdict: s.run(), Steps: s.steps}
	switch p.Verdict {
	case Linearizable:
		p.Order = make([]int, len(s.order))
		for i, op := range s.order {
			p.Order[i] = op.ID
		}
	case Illegal:
		p.Counterexample = explain(m, ops, s.furthest, maxSteps)
	}
	return p
}
