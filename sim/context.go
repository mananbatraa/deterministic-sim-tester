package sim

import (
	"cmp"
	"fmt"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/eventq"
	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// nodeCtx is the Context of one incarnation of a node.
type nodeCtx struct {
	s    *Sim
	n    *nodeState
	inc  int
	rand *rng.Rand
	disk Disk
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
func (c *nodeCtx) Now() time.Duration { return c.s.clock.Now(c.n.id, c.s.now) }
func (c *nodeCtx) Wall() time.Time    { return c.s.clock.Wall(c.n.id, c.s.now) }
func (c *nodeCtx) Stable() Stable     { return stable{c} }
func (c *nodeCtx) Disk() Disk         { return c.disk }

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
	t := armedTimer{id: id, tag: tag, due: model.AddTime(c.Now(), max(delay, 0))}
	t.handle = s.pushAt(s.clock.When(n.id, s.now, t.due), t.item(n))
	n.timers = append(n.timers, t) // IDs only grow, so this stays sorted
	s.stats.TimersSet++
	s.emitNode(n, trace.Event{Kind: trace.KindTimerSet, Ref: uint64(id), Name: tag})
	return id
}

func (c *nodeCtx) CancelTimer(id TimerID) bool {
	if !c.usable("CancelTimer") {
		return false
	}
	i, ok := c.n.findTimer(id)
	if !ok || c.n.timers[i].device {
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

// armedTimer is a pending timer or device completion, which share their IDs.
// While the node is paused and the timer has come due, its handle is stale and
// the timer waits in the node's backlog.
type armedTimer struct {
	id     TimerID
	handle eventq.Handle
	tag    string
	due    time.Duration // on the node's monotonic clock

	device bool // a device completion, for which only done is set
	done   func(Context)
}

// item returns the event to queue for the timer.
func (t *armedTimer) item(n *nodeState) item {
	it := item{kind: itemTimer, node: n, ref: uint64(t.id), name: t.tag}
	if t.device {
		it.kind, it.done = itemDevice, t.done
	}
	return it
}

func (n *nodeState) findTimer(id TimerID) (int, bool) {
	return slices.BinarySearchFunc(n.timers, id, func(t armedTimer, id TimerID) int {
		return cmp.Compare(t.id, id)
	})
}
