package lincheck

import (
	"cmp"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/mananbatraa/deterministic-sim-tester/history"
)

// Counterexample explains why the operations on one key are not linearizable.
//
// There was a moment when the clients could first have known: the return of the
// Culprit. Everything up to then can be explained without that reply, but not
// with it, whatever happens later. The Culprit is where the damage shows; the
// mistake was often made earlier.
//
// A Counterexample is an error with a message of one line. [Counterexample.Explain]
// has the details.
type Counterexample struct {
	// Model is the name of the model.
	Model string
	// Key is the key concerned, or empty for a model that is checked whole.
	Key string
	// Culprit is the operation whose reply cannot be explained.
	Culprit history.Op
	// Ops are the operations up to that moment, in the order of their
	// invocation, as they were known then: a reply that came later is
	// unknown. Failed operations are left out. They keep their IDs.
	Ops []history.Op
	// Order is the best attempt: as many known operations as can be put in order
	// before there is no way on, with no more unknown ones than it takes. It holds
	// IDs.
	Order []int
	// Next is the ID of the operation that ends the attempt: it returns before
	// any other that is missing, so it must be put in order now, and cannot. It
	// is nearly always the Culprit. It is another if the Culprit is concurrent
	// with it and could have helped, had its reply been different.
	Next int
	// State describes the object after Order.
	State string
	// Stuck are the IDs of the known operations that are missing from Order and
	// had begun when Next returned, including Next. The model refuses the reply of
	// every one in this state.
	Stuck []int
	// Late reports that the budget was too small to find the first such moment.
	// The violation is real, but an earlier operation may show it.
	Late bool
}

// explain finds the counterexample in an illegal history. The return at position
// furthest is the last that any order can reach, so nothing before it can be the
// culprit.
func explain(m Model, ops []*history.Op, furthest, maxSteps int) *Counterexample {
	var returns []int
	for _, op := range ops {
		if op.Outcome == history.OK && op.Return.Pos >= furthest {
			returns = append(returns, op.Return.Pos)
		}
	}
	slices.Sort(returns)

	// A history that begins with an illegal one is illegal, so this can be
	// searched by halves. Usually it is the first: try that before the others.
	c := &Counterexample{Model: m.Name}
	illegal := func(i int) bool {
		v := newSearch(m.Init(), ops, returns[i], maxSteps).run()
		c.Late = c.Late || v == Unknown
		return v == Illegal
	}
	first := 0
	if len(returns) > 1 && !illegal(0) {
		first = 1 + sort.Search(len(returns)-2, func(i int) bool { return illegal(i + 1) })
	}

	limit := returns[first]
	s := newSearch(m.Init(), ops, limit, maxSteps)
	reached, left, length := 0, 0, 0
	s.onDeadEnd = func(w *way, ret *entry) {
		size := len(s.order) + len(w.path)
		if ret.pos < furthest { // in a long history most are, so save the work
			return
		}
		// Prefer to get far, then many known operations, then few unknown ones.
		better := cmp.Or(cmp.Compare(ret.pos, reached), cmp.Compare(left, s.left), cmp.Compare(length, size))
		if better <= 0 {
			return
		}
		reached, left, length = ret.pos, s.left, size
		c.Next = ret.op.ID
		c.State = w.state.String()
		c.Order = c.Order[:0]
		for _, op := range s.order {
			c.Order = append(c.Order, op.ID)
		}
		for _, i := range w.path {
			c.Order = append(c.Order, s.options[i].op.ID)
		}
		c.Stuck = c.Stuck[:0]
		for e := s.head.next; e != ret; e = e.next {
			c.Stuck = append(c.Stuck, e.op.ID)
		}
	}
	s.run()

	for _, op := range ops {
		if op.Outcome == history.Fail || op.Invoke.Pos > limit {
			continue
		}
		if op.Return.Pos == limit {
			c.Culprit = *op
		}
		known := *op
		if op.Return.Pos > limit {
			known.Outcome, known.Reply, known.Note, known.Return = history.Info, history.Reply{}, "", history.Moment{}
		}
		c.Ops = append(c.Ops, known)
	}
	return c
}

func (c *Counterexample) object() string {
	if c.Key == "" {
		return c.Model
	}
	return fmt.Sprintf("%s %q", c.Model, c.Key)
}

// Error implements error.
func (c *Counterexample) Error() string {
	return fmt.Sprintf("%s is not linearizable: no order explains %v", c.object(), &c.Culprit)
}

// shownOrder is how much of a long order Explain shows.
const shownOrder = 12

// Explain describes the counterexample on several lines.
func (c *Counterexample) Explain() string {
	byID := make(map[int]*history.Op, len(c.Ops))
	for i := range c.Ops {
		byID[c.Ops[i].ID] = &c.Ops[i]
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s is not linearizable.\nNo order explains the reply to\n  %v\n", c.object(), &c.Culprit)
	if c.Late {
		b.WriteString("(The search budget ran out; an earlier operation may show it too.)\n")
	}
	if len(c.Order) == 0 {
		b.WriteString("There is no way to begin.\n")
	} else {
		b.WriteString("The longest order that is possible:\n")
		from := max(0, len(c.Order)-shownOrder)
		if from > 0 {
			fmt.Fprintf(&b, "  ... %d more ...\n", from)
		}
		for _, id := range c.Order[from:] {
			fmt.Fprintf(&b, "  %v\n", byID[id])
		}
	}
	fmt.Fprintf(&b, "The state is then %s, #%d has to be next, and none of these can be:\n", c.State, c.Next)
	for _, id := range c.Stuck {
		fmt.Fprintf(&b, "  %v\n", byID[id])
	}
	return b.String()
}
