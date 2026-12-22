package sim

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/eventq"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// nodeCtx is the Context of one incarnation of a node.
type nodeCtx struct {
	s    *Sim
	n    *nodeState
	inc  int
	rand *rng.Rand
	dead bool // the incarnation crashed
}

var _ Context = (*nodeCtx)(nil)

// usable reports whether an effect should happen. Effects of a dead
// incarnation vanish silently; effects outside the node's own callback are
// harness bugs.
func (c *nodeCtx) usable(op string) bool {
	if c.dead {
		return false
	}
	if c.s.active != c {
		c.s.fail(&Failure{
			Kind: FailMisuse, Node: c.n.id,
			Msg: op + " called outside the callback that owns the Context",
		})
		return false
	}
	return true
}

func (c *nodeCtx) ID() NodeID         { return c.n.id }
func (c *nodeCtx) Nodes() []NodeID    { return c.s.Nodes() }
func (c *nodeCtx) Incarnation() int   { return c.inc }
func (c *nodeCtx) Now() time.Duration { return c.s.now }
func (c *nodeCtx) Stable() Stable     { return stable{c} }

func (c *nodeCtx) Rand() *rng.Rand {
	c.usable("Rand")
	return c.rand
}

func (c *nodeCtx) Send(to NodeID, msg Message) {
	if c.usable("Send") {
		c.s.send(c.n, to, msg)
	}
}

func (c *nodeCtx) SetTimer(delay time.Duration, tag string) TimerID {
	if !c.usable("SetTimer") {
		return 0
	}
	s, n := c.s, c.n
	s.lastTimer++
	id := s.lastTimer
	h := s.push(delay, item{kind: itemTimer, node: n, ref: uint64(id), name: tag})
	n.timers = append(n.timers, armedTimer{id: id, handle: h}) // IDs only grow, so this stays sorted
	s.stats.TimersSet++
	s.emitNode(n, trace.Event{Kind: trace.KindTimerSet, Ref: uint64(id), Name: tag})
	return id
}

func (c *nodeCtx) CancelTimer(id TimerID) bool {
	if !c.usable("CancelTimer") {
		return false
	}
	i, ok := c.n.findTimer(id)
	if !ok {
		return false
	}
	c.s.queue.Remove(c.n.timers[i].handle)
	c.n.timers = slices.Delete(c.n.timers, i, i+1)
	c.s.stats.TimersCancelled++
	c.s.emitNode(c.n, trace.Event{Kind: trace.KindTimerCancel, Ref: uint64(id)})
	return true
}

func (c *nodeCtx) Logf(format string, args ...any) {
	if c.usable("Logf") {
		c.s.emitNode(c.n, trace.Event{Kind: trace.KindLog, Detail: fmt.Sprintf(format, args...)})
	}
}

func (c *nodeCtx) Failf(format string, args ...any) {
	if c.usable("Failf") {
		c.s.fail(&Failure{Kind: FailAssertion, Node: c.n.id, Msg: fmt.Sprintf(format, args...)})
	}
}

// armedTimer is a pending timer. While the node is paused and the timer has
// come due, its handle is stale and the timer waits in the node's backlog.
type armedTimer struct {
	id     TimerID
	handle eventq.Handle
}

func (n *nodeState) findTimer(id TimerID) (int, bool) {
	return slices.BinarySearchFunc(n.timers, id, func(t armedTimer, id TimerID) int {
		return cmp.Compare(t.id, id)
	})
}
