package target

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// Load limits the workload of a run to a part of what the target would do. The
// zero value is the whole workload.
//
// It exists for the shrinker. A failure that needs three operations is easier to
// understand without the three hundred others.
type Load struct {
	// From is when the first operation may begin. Clients wait for it on their own
	// clocks, which can be fast or slow.
	From time.Duration
	// Ops is how many operations to begin, counted over all clients in the order
	// in which they come up. Zero means as many as the target wants.
	Ops int
	// Skip lists operations that are left out, by their number from 1, in
	// ascending order. They count towards Ops.
	Skip []int
}

// IsZero reports whether l is the whole workload.
func (l Load) IsZero() bool { return l.From == 0 && l.Ops == 0 && len(l.Skip) == 0 }

// String describes the limits, or returns "" if there are none.
func (l Load) String() string {
	if l.IsZero() {
		return ""
	}
	text := "all operations"
	switch {
	case l.Ops == 1:
		text = "1 operation"
	case l.Ops > 1:
		text = strconv.Itoa(l.Ops) + " operations"
	}
	if l.From > 0 {
		text += " from " + l.From.String() + " on"
	}
	if len(l.Skip) > 0 {
		numbers := make([]string, len(l.Skip))
		for i, n := range l.Skip {
			numbers[i] = strconv.Itoa(n)
		}
		text += " without " + strings.Join(numbers, ", ")
	}
	return text
}

// Validate checks the limits.
func (l Load) Validate() error {
	errs := []error{model.NotNegative("From", l.From), model.NotNegative("Ops", int64(l.Ops))}
	for i, n := range l.Skip {
		switch {
		case n < 1 || l.Ops > 0 && n > l.Ops:
			errs = append(errs, fmt.Errorf("the list Skip names operation %d, which does not exist", n))
		case i > 0 && n <= l.Skip[i-1]:
			errs = append(errs, errors.New("the list Skip is not in ascending order"))
		}
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("target: load: %w", err)
	}
	return nil
}

// Turn is what a client should do with its next operation.
type Turn uint8

// Turns.
const (
	// Go: carry it out.
	Go Turn = iota
	// Skip: leave it out and go on with the next one.
	Skip
	// Stop: do nothing more, ever.
	Stop
)

// Gate applies a [Load] to a run. The workload of a target has to ask it before
// every operation. A nil Gate lets everything pass.
type Gate struct {
	s     *sim.Sim
	load  Load
	begun int
}

// Limited reports whether a part of the workload is left out. If it is, a check
// that relies on operations going on must not be made.
func (g *Gate) Limited() bool { return g != nil && !g.load.IsZero() }

// Wait returns how long it takes until operations may begin. A client adds it to the
// pause before an operation.
func (g *Gate) Wait() time.Duration {
	if g == nil {
		return 0
	}
	return max(g.load.From-g.s.Now(), 0)
}

// Next counts an operation and says what to do with it. A client should make all
// random choices for the operation in any case, so that leaving it out changes
// as little as possible about the next ones.
func (g *Gate) Next() Turn {
	switch {
	case g == nil:
		return Go
	case g.load.Ops > 0 && g.begun >= g.load.Ops:
		return Stop
	}
	g.begun++
	if _, skip := slices.BinarySearch(g.load.Skip, g.begun); skip {
		return Skip
	}
	return Go
}
