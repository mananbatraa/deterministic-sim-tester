package sim

import (
	"fmt"
	"math"
	"reflect"
	"runtime/debug"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// StopReason says why a run stopped.
type StopReason uint8

// Stop reasons. Idle and Deadline are pauses: more work can be scheduled and
// the run continued. The others are final.
const (
	// StopNone: the run has not stopped.
	StopNone StopReason = iota
	// StopIdle: no events are left.
	StopIdle
	// StopDeadline: RunUntil or RunFor reached its deadline.
	StopDeadline
	// StopMaxTime: virtual time reached Config.MaxTime.
	StopMaxTime
	// StopMaxEvents: the event budget ran out.
	StopMaxEvents
	// StopRequested: the harness called Stop.
	StopRequested
	// StopFailed: the run failed; see Result.Failure.
	StopFailed
)

// String returns the reason's name.
func (r StopReason) String() string {
	names := [...]string{"none", "idle", "deadline", "max-time", "max-events", "stopped", "failed"}
	if int(r) < len(names) {
		return names[r]
	}
	return fmt.Sprintf("reason(%d)", uint8(r))
}

// Result summarises a run at the moment it stopped.
type Result struct {
	// Seed is the seed of the run.
	Seed uint64
	// Reason says why the run stopped.
	Reason StopReason
	// Time is the virtual time reached.
	Time time.Duration
	// Events is how many events ran.
	Events uint64
	// Hash identifies the execution.
	Hash trace.Hash
	// Stats are the run's counters.
	Stats Stats
	// Failure is what went wrong, or nil.
	Failure *Failure
}

// Run runs until nothing is left to do or a budget, a failure or Stop ends
// the run.
func (s *Sim) Run() Result { return s.runUntil(math.MaxInt64, false) }

// RunUntil runs all events up to and including virtual time t and then
// advances the clock to t, even if the simulation went idle earlier.
func (s *Sim) RunUntil(t time.Duration) Result { return s.runUntil(t, true) }

// RunFor is RunUntil for a span starting now.
func (s *Sim) RunFor(d time.Duration) Result {
	t := s.now + max(d, 0)
	if t < s.now {
		t = math.MaxInt64
	}
	return s.RunUntil(t)
}

// Stop ends the run after the current event.
func (s *Sim) Stop() {
	if s.ended == StopNone {
		s.ended = StopRequested
	}
}

func (s *Sim) runUntil(deadline time.Duration, advance bool) Result {
	if s.inEvent {
		s.misuse(noNode, "Run called from inside an event")
		return s.result(StopFailed)
	}
	for {
		if s.ended != StopNone {
			return s.result(s.ended)
		}
		at, ok := s.queue.PeekTime()
		next := time.Duration(at)
		limit := s.cfg.MaxTime
		if limit > 0 && limit <= deadline && (ok || advance) && (!ok || next > limit) {
			s.advance(limit)
			s.ended = StopMaxTime
			continue
		}
		switch {
		case ok && next <= deadline:
			s.step()
		case advance:
			s.advance(deadline)
			return s.result(StopDeadline)
		default:
			return s.result(StopIdle)
		}
	}
}

// Step runs the next event and reports whether there was one to run. It
// honours the same budgets as Run.
func (s *Sim) Step() bool {
	if s.inEvent {
		s.misuse(noNode, "Step called from inside an event")
		return false
	}
	if s.ended != StopNone {
		return false
	}
	at, ok := s.queue.PeekTime()
	if !ok {
		return false
	}
	if limit := s.cfg.MaxTime; limit > 0 && time.Duration(at) > limit {
		s.advance(limit)
		s.ended = StopMaxTime
		return false
	}
	before := s.events
	s.step()
	return s.events > before
}

func (s *Sim) result(reason StopReason) Result {
	return Result{
		Seed: s.cfg.Seed, Reason: reason, Time: s.now, Events: s.events,
		Hash: s.Hash(), Stats: s.stats, Failure: s.failure,
	}
}

func (s *Sim) advance(t time.Duration) {
	if t > s.now {
		s.now = t
		s.atInstant = 0
	}
}

// step runs the earliest event. The queue must not be empty.
func (s *Sim) step() {
	if s.events >= s.cfg.MaxEvents {
		s.ended = StopMaxEvents
		return
	}
	at, it, _ := s.queue.Pop()
	s.advance(time.Duration(at))
	s.events++
	s.atInstant++
	if s.atInstant > s.cfg.MaxEventsPerInstant {
		s.fail(&Failure{
			Kind: FailLivelock, Node: noNode,
			Msg: fmt.Sprintf("%d events ran without time advancing", s.atInstant),
		})
		return
	}

	owner := noNode
	if it.node != nil {
		owner = it.node.id
	}
	s.guard(owner, func() { s.dispatch(it) })
	for _, c := range s.checks {
		if s.failure != nil {
			return
		}
		s.guard(noNode, func() {
			if err := c.fn(); err != nil {
				s.fail(&Failure{Kind: FailInvariant, Check: c.name, Node: noNode, Err: err, Msg: c.name + ": " + err.Error()})
			}
		})
	}
}

// guard runs fn as part of an event and turns a panic into a failure.
func (s *Sim) guard(owner NodeID, fn func()) {
	s.inEvent = true
	defer func() {
		s.inEvent = false
		s.active = nil
		if p := recover(); p != nil {
			err, _ := p.(error)
			s.fail(&Failure{
				Kind: FailPanic, Node: owner, Err: err,
				Msg: fmt.Sprint(p), Stack: string(debug.Stack()),
			})
		}
	}()
	fn()
}

func (s *Sim) dispatch(it item) {
	switch it.kind {
	case itemControl:
		s.emit(trace.Event{Kind: trace.KindControl, Node: trace.NoNode, Peer: trace.NoNode, Name: it.name})
		it.control()
		return
	case itemBoot:
		s.bootNode(it.node)
		return
	}

	n := it.node
	if it.kind == itemMessage && !it.arrived {
		it.arrived = true // a packet waiting for a paused node is not asked about again
		if !s.admitted(it) {
			return
		}
	}
	if n.status != StatusUp {
		s.dropAtNode(it, "node is "+n.status.String())
		return
	}
	if n.paused {
		n.backlog = append(n.backlog, it)
		return
	}
	switch it.kind {
	case itemMessage:
		s.deliver(n, it)
	case itemTimer:
		if i, ok := n.findTimer(TimerID(it.ref)); ok {
			n.timers = append(n.timers[:i], n.timers[i+1:]...)
		}
		s.stats.TimersFired++
		s.emitNode(n, trace.Event{Kind: trace.KindTimerFire, Ref: it.ref, Name: it.name})
		s.active = n.ctx
		n.impl.Timer(n.ctx, TimerID(it.ref), it.name)
	case itemDevice:
		if i, ok := n.findTimer(TimerID(it.ref)); ok {
			n.timers = append(n.timers[:i], n.timers[i+1:]...)
		}
		s.active = n.ctx
		it.done(n.ctx)
	case itemInvoke:
		s.emitNode(n, trace.Event{Kind: trace.KindInvoke, Name: it.name})
		s.active = n.ctx
		it.invoke(n.ctx, n.impl)
	}
}

func (s *Sim) bootNode(n *nodeState) {
	n.boots++
	ctx := &nodeCtx{
		s: s, n: n, inc: n.boots,
		// A stream per incarnation: how much one life of a node draws does not
		// affect the next.
		rand: s.newStream(fmt.Sprintf("node/%d/%d", int(n.id), n.boots)),
	}
	s.stats.Boots++
	s.emitNode(n, trace.Event{Kind: trace.KindBoot, Name: n.name, Ref: uint64(n.boots)})
	d := &Device{ctx}
	ctx.disk = noDisk{d}
	if s.disks != nil {
		ctx.disk = s.disks.Mount(d)
	}
	impl := n.factory(n.id)
	if impl == nil {
		s.misuse(n.id, "the node factory returned nil")
		return
	}
	closer, _ := impl.(Closer)
	if n.status != StatusBooting {
		if closer != nil {
			closer.Close()
		}
		return // the factory reached around the engine and crashed its own node
	}
	n.status, n.ctx, n.impl, n.closer = StatusUp, ctx, impl, closer
	s.active = ctx
	impl.Start(ctx)
}

func (s *Sim) deliver(n *nodeState, it item) {
	if !s.cfg.SkipMutationCheck {
		// The payload encoded fine when it was sent, so an encoding error
		// also means it changed.
		if d, _, err := s.digest(it.msg); err != nil || d != it.digest {
			s.fail(&Failure{
				Kind: FailMutation, Node: n.id,
				Msg: fmt.Sprintf("message %d (%s) from %v changed after it was sent; copy data that is still in use before sending it", it.ref, it.name, it.from),
			})
			return
		}
	}
	n.lamport = max(n.lamport, it.lamport)
	s.stats.Delivered++
	s.emitNode(n, trace.Event{Kind: trace.KindDeliver, Peer: int(it.from), Ref: it.ref, Name: it.name, Digest: it.digest})
	s.active = n.ctx
	n.impl.Receive(n.ctx, it.from, it.msg)
}

// admitted asks the network whether an arriving packet gets through and
// records the loss if it does not.
func (s *Sim) admitted(it item) bool {
	if s.admit == nil {
		return true
	}
	ok, reason := s.admit.Admit(Packet{ID: it.ref, SentAt: it.sentAt, From: it.from, To: it.node.id, Msg: it.msg, Size: it.size})
	if ok {
		return true
	}
	if reason == "" {
		reason = "lost"
	}
	s.dropAtNode(it, reason)
	return false
}

// dropAtNode records a message or call that reached a node unable to take it.
func (s *Sim) dropAtNode(it item, reason string) {
	e := trace.Event{
		Kind: trace.KindDrop, Node: int(it.node.id), Peer: trace.NoNode,
		Lamport: it.node.lamport, Ref: it.ref, Name: it.name, Detail: reason,
	}
	if it.kind == itemMessage {
		e.Peer = int(it.from)
		s.stats.Dropped++
	}
	s.emit(e)
}

func messageName(msg Message) string { return reflect.TypeOf(msg).String() }
