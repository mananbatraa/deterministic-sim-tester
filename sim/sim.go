package sim

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/canon"
	"github.com/mananbatraa/deterministic-sim-tester/internal/eventq"
	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// Default budgets.
const (
	// DefaultMaxEvents bounds a run whose Config sets no event budget.
	DefaultMaxEvents = 10_000_000
	// DefaultMaxEventsPerInstant is the default livelock threshold.
	DefaultMaxEventsPerInstant = 100_000
)

// Config describes a run. The zero value is usable: seed 0, a reliable
// network with 1-10 ms latency, no time limit and default budgets.
type Config struct {
	// Seed determines every random choice.
	Seed uint64
	// MaxTime ends the run once virtual time reaches it. Zero means no limit.
	MaxTime time.Duration
	// MaxEvents ends the run after that many events. Zero means
	// DefaultMaxEvents.
	MaxEvents uint64
	// MaxEventsPerInstant fails the run as livelocked when more events than
	// this run at one instant. Zero means DefaultMaxEventsPerInstant.
	MaxEventsPerInstant uint64
	// Network builds the network. Nil means UniformLatency with the default
	// bounds.
	Network NetworkFactory
	// Clock builds the clocks of the nodes. Nil means that every node has
	// perfect time.
	Clock ClockFactory
	// Disk builds the disks of the nodes. Nil means that they have none and
	// must use Context.Stable.
	Disk DiskFactory
	// Trace, if set, receives every event. Hashing happens regardless.
	Trace trace.Sink
	// SkipMutationCheck turns off the check that messages do not change in
	// flight, which costs a second encoding of every message.
	SkipMutationCheck bool
}

func (c Config) validate() error {
	if c.MaxTime < 0 {
		return fmt.Errorf("sim: MaxTime is negative: %v", c.MaxTime)
	}
	return nil
}

// Status is the state of a node.
type Status uint8

// Node states.
const (
	// StatusDown: the node has not booted yet or has crashed.
	StatusDown Status = iota
	// StatusBooting: a boot is queued at the current time.
	StatusBooting
	// StatusUp: the node is running, or paused.
	StatusUp
)

// String returns the state's name.
func (s Status) String() string {
	switch s {
	case StatusDown:
		return "down"
	case StatusBooting:
		return "booting"
	case StatusUp:
		return "up"
	default:
		return fmt.Sprintf("status(%d)", uint8(s))
	}
}

// Stats counts what happened in a run.
type Stats struct {
	// Sent counts messages handed to Send. Delivered counts copies received.
	// Dropped counts packets the network lost plus copies that reached a node
	// that was down.
	Sent, Delivered, Dropped uint64
	// Duplicated counts copies beyond the first that the network created.
	Duplicated uint64
	// Timer counts.
	TimersSet, TimersFired, TimersCancelled uint64
	// Boots counts first boots and restarts, Crashes counts crashes and kills.
	Boots, Crashes, Pauses uint64
}

type nodeState struct {
	id      NodeID
	name    string
	factory Factory
	status  Status
	paused  bool
	impl    Node     // nil unless up
	ctx     *nodeCtx // nil unless up
	closer  Closer   // impl, if it is one and still open
	boots   int
	boot    eventq.Handle // pending boot while booting
	timers  []armedTimer  // sorted by ID
	backlog []item        // events that came due while paused
	lamport uint64
	stable  stableData
	warm    bool // killed, and the operating system still holds unsynced data
}

type itemKind uint8

const (
	itemBoot itemKind = iota
	itemMessage
	itemTimer
	itemInvoke
	itemControl
	itemDevice
)

// item is a queued event. Which fields are set depends on kind.
type item struct {
	kind    itemKind
	node    *nodeState
	from    NodeID
	msg     Message
	digest  uint64
	lamport uint64
	ref     uint64
	sentAt  time.Duration
	size    int
	arrived bool // passed the network, or never crossed it
	name    string
	invoke  func(Context, Node)
	control func()
	done    func(Context)
}

type stream struct {
	name string
	r    *rng.Rand
}

type check struct {
	name string
	fn   func() error
}

// Sim is one simulated run. It is not safe for concurrent use, but separate
// Sims are independent and can run in parallel.
type Sim struct {
	cfg     Config
	root    *rng.Rand
	streams []stream
	net     Network
	admit   Admitter // net, if it implements Admitter
	clock   Clock
	disks   Disks // nil if there are none
	nodes   []*nodeState
	checks  []check

	queue     eventq.Queue[item]
	now       time.Duration
	events    uint64 // events dispatched
	atInstant uint64 // events dispatched at the current time
	lastMsg   uint64
	lastTimer TimerID

	active    *nodeCtx // context of the callback in progress
	inEvent   bool
	failure   *Failure
	faults    []activeFault // sorted by ID
	lastFault FaultID
	ended     StopReason // sticky end of the run, or StopNone

	buggify *Buggify       // nil while off
	points  []buggifyPoint // sorted by name

	hasher   *trace.Hasher
	traceSeq uint64
	stats    Stats

	encodeBuf []byte
	delayBuf  []time.Duration
}

// New returns a run at virtual time zero with no nodes.
func New(cfg Config) (*Sim, error) {
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	if cfg.MaxEvents == 0 {
		cfg.MaxEvents = DefaultMaxEvents
	}
	if cfg.MaxEventsPerInstant == 0 {
		cfg.MaxEventsPerInstant = DefaultMaxEventsPerInstant
	}
	if cfg.Network == nil {
		cfg.Network = UniformLatency(DefaultMinLatency, DefaultMaxLatency)
	}
	s := &Sim{cfg: cfg, root: rng.New(cfg.Seed), hasher: trace.NewHasher()}
	s.net = cfg.Network(s.newStream("net"))
	if s.net == nil {
		return nil, errors.New("sim: Config.Network returned nil")
	}
	s.admit, _ = s.net.(Admitter)
	s.clock = trueClock{}
	if cfg.Clock != nil {
		if s.clock = cfg.Clock(s.newStream("clock")); s.clock == nil {
			return nil, errors.New("sim: Config.Clock returned nil")
		}
	}
	if cfg.Disk != nil {
		if s.disks = cfg.Disk(s.newStream("disk")); s.disks == nil {
			return nil, errors.New("sim: Config.Disk returned nil")
		}
	}
	for _, part := range []any{s.net, s.clock, s.disks} {
		if a, ok := part.(Attacher); ok {
			a.Attach(s)
		}
	}
	return s, nil
}

// newStream forks a stream whose draw count becomes part of the run's hash.
func (s *Sim) newStream(name string) *rng.Rand {
	r := s.root.Fork(name)
	s.streams = append(s.streams, stream{name, r})
	return r
}

// Rand returns the harness stream with the given name, creating it on first
// use. Workloads and fault generators should each use their own name, so that
// changing one does not shift the random choices of another.
func (s *Sim) Rand(name string) *rng.Rand {
	name = "user/" + name
	for _, st := range s.streams {
		if st.name == name {
			return st.r
		}
	}
	return s.newStream(name)
}

// AddNode registers a node and schedules its first boot at the current time.
// name is for display. A nil factory fails the run.
func (s *Sim) AddNode(name string, f Factory) NodeID {
	n := &nodeState{id: NodeID(len(s.nodes)), name: name, factory: f}
	s.nodes = append(s.nodes, n)
	if f == nil {
		s.misuse(n.id, "AddNode called with a nil factory")
		return n.id
	}
	s.scheduleBoot(n)
	return n.id
}

// Nodes returns the IDs of all nodes in order.
func (s *Sim) Nodes() []NodeID {
	ids := make([]NodeID, len(s.nodes))
	for i := range ids {
		ids[i] = NodeID(i)
	}
	return ids
}

// Name returns the display name of a node, or "" for an unknown ID.
func (s *Sim) Name(id NodeID) string {
	if n := s.lookup(id); n != nil {
		return n.name
	}
	return ""
}

// Status returns the state of a node. An unknown node is down.
func (s *Sim) Status(id NodeID) Status {
	if n := s.lookup(id); n != nil {
		return n.status
	}
	return StatusDown
}

// Paused reports whether a node is paused.
func (s *Sim) Paused(id NodeID) bool {
	n := s.lookup(id)
	return n != nil && n.paused
}

// Node returns the running Node value, or nil if the node is not up. It is
// meant for checks that inspect state; changing the state from outside is
// what [Sim.Invoke] is for.
func (s *Sim) Node(id NodeID) Node {
	if n := s.lookup(id); n != nil {
		return n.impl
	}
	return nil
}

// StableValue returns a copy of a value in a node's stable storage, whether
// or not the node is up.
func (s *Sim) StableValue(id NodeID, key string) ([]byte, bool) {
	if n := s.lookup(id); n != nil {
		return n.stable.get(key)
	}
	return nil, false
}

// Now returns the virtual time since the start of the run.
func (s *Sim) Now() time.Duration { return s.now }

// Network returns the network that Config.Network built, for harness code
// that changes its behaviour during the run.
func (s *Sim) Network() Network { return s.net }

// Seed returns the seed of the run.
func (s *Sim) Seed() uint64 { return s.cfg.Seed }

// Events returns how many events have run.
func (s *Sim) Events() uint64 { return s.events }

// Pending returns how many events are queued. Events held back by a paused
// node do not count.
func (s *Sim) Pending() int { return s.queue.Len() }

// Stats returns the counters so far.
func (s *Sim) Stats() Stats { return s.stats }

// Err returns the failure that ended the run, or nil.
func (s *Sim) Err() error {
	if s.failure == nil {
		return nil // not a typed nil
	}
	return s.failure
}

// Hash identifies the execution so far: every trace event plus the number of
// values drawn from every random stream.
func (s *Sim) Hash() trace.Hash {
	var b []byte
	for _, st := range s.streams {
		b = binary.AppendUvarint(b, uint64(len(st.name)))
		b = append(b, st.name...)
		b = binary.AppendUvarint(b, st.r.Draws())
	}
	return s.hasher.Sum(b)
}

// At schedules fn at virtual time t, or now if t has passed. Harness code
// uses it for faults and other actions on the simulation itself. name
// appears in the trace.
func (s *Sim) At(t time.Duration, name string, fn func()) {
	if fn == nil {
		s.misuse(noNode, "At called with a nil function")
		return
	}
	s.push(max(t, s.now)-s.now, item{kind: itemControl, name: name, control: fn})
}

// Invoke schedules a call into a node at virtual time t, or now if t has
// passed. It is how a workload submits requests: fn runs as if it were one of
// the node's own callbacks. If the node is down at that time the call is
// lost; if it is paused the call waits.
func (s *Sim) Invoke(t time.Duration, id NodeID, name string, fn func(ctx Context, n Node)) {
	n := s.mustLookup(id, "Invoke")
	if n == nil {
		return
	}
	if fn == nil {
		s.misuse(id, "Invoke called with a nil function")
		return
	}
	s.push(max(t, s.now)-s.now, item{kind: itemInvoke, node: n, name: name, invoke: fn})
}

// AfterEvent registers a check that runs after every event. An error fails
// the run. Checks run in registration order.
func (s *Sim) AfterEvent(name string, fn func() error) {
	if fn == nil {
		s.misuse(noNode, "AfterEvent called with a nil function")
		return
	}
	s.checks = append(s.checks, check{name, fn})
}

// Crash cuts the power of a node at once: its volatile state, timers and
// pending boot are gone, and so is what its disk had not made durable; stable
// storage stays. Messages it already sent remain in flight, and so do messages
// addressed to it, which arrive if it is up again by then. It reports false if
// the node was already down, unless [Sim.Kill] took it down: then the power
// failure still costs the unsynced data.
func (s *Sim) Crash(id NodeID) bool {
	n := s.mustLookup(id, "Crash")
	if n == nil || n.status == StatusDown && !n.warm {
		return false
	}
	s.stop(n, "")
	n.warm = false
	if s.disks != nil {
		if detail, digest := s.disks.PowerLoss(id); detail != "" {
			s.emitNode(n, trace.Event{Kind: trace.KindDiskCrash, Detail: detail, Digest: digest})
		}
	}
	return true
}

// Kill ends the process on a node but not the machine under it, like kill -9:
// it is Crash, except that data the node wrote to its disk without syncing it
// survives in the page cache. It reports false if the node was already down.
func (s *Sim) Kill(id NodeID) bool {
	n := s.mustLookup(id, "Kill")
	if n == nil || n.status == StatusDown {
		return false
	}
	s.stop(n, "killed")
	if s.disks != nil {
		n.warm = true
		s.disks.Kill(id)
	}
	return true
}

// Terminate asks the process on a node to end, like SIGTERM: a [Terminator] decides for itself what to do and when, and any other
// node is killed. The request is an event of its own at the current time, and waits if the
// node is paused. The node counts as up until somebody kills or crashes it. It reports false if the node is down.
func (s *Sim) Terminate(id NodeID) bool {
	n := s.mustLookup(id, "Terminate")
	if n == nil || n.status == StatusDown {
		return false
	}
	s.Invoke(s.now, id, "terminate", func(ctx Context, n Node) {
		if t, ok := n.(Terminator); !ok || !t.Terminate(ctx) {
			s.Kill(id)
		}
	})
	return true
}

// Close releases what the running nodes hold (see [Closer]) and ends the run if
// it has not ended yet. The state of the nodes stays there to be looked at.
// Only runs that have such nodes need it; closing twice is fine.
func (s *Sim) Close() {
	if s.inEvent {
		s.misuse(noNode, "Close called from inside an event")
		return
	}
	s.Stop()
	for _, n := range s.nodes {
		n.close()
	}
}

func (n *nodeState) close() {
	if c := n.closer; c != nil {
		n.closer = nil
		c.Close()
	}
}

// stop takes a node down and discards its volatile state.
func (s *Sim) stop(n *nodeState, detail string) {
	s.queue.Remove(n.boot)
	for _, t := range n.timers {
		s.queue.Remove(t.handle)
	}
	if n.ctx != nil {
		n.ctx.dead = true
	}
	n.close()
	backlog := n.backlog
	n.boot, n.timers, n.backlog = eventq.Handle{}, nil, nil
	n.ctx, n.impl, n.paused = nil, nil, false
	n.status = StatusDown
	s.stats.Crashes++
	s.emitNode(n, trace.Event{Kind: trace.KindCrash, Detail: detail})
	for _, it := range backlog {
		if it.kind != itemTimer && it.kind != itemDevice {
			s.dropAtNode(it, "node crashed while paused")
		}
	}
}

// Restart boots a node that is down. The boot is a separate event at the
// current time. It reports false if the node is up or already booting.
func (s *Sim) Restart(id NodeID) bool {
	n := s.mustLookup(id, "Restart")
	if n == nil || n.status != StatusDown || n.factory == nil {
		return false
	}
	s.scheduleBoot(n)
	return true
}

// Pause freezes a node, like a long garbage collection or a suspended
// virtual machine: it keeps its state, but messages, timers and calls wait
// until Resume. It reports false if the node is not up or already paused.
func (s *Sim) Pause(id NodeID) bool {
	n := s.mustLookup(id, "Pause")
	if n == nil || n.status != StatusUp || n.paused {
		return false
	}
	n.paused = true
	s.stats.Pauses++
	s.emitNode(n, trace.Event{Kind: trace.KindPause})
	return true
}

// Resume lets a paused node continue. Everything that came due during the
// pause is delivered now, keeping its relative order. It reports false if the node
// is not paused.
func (s *Sim) Resume(id NodeID) bool {
	n := s.mustLookup(id, "Resume")
	if n == nil || !n.paused {
		return false
	}
	n.paused = false
	s.emitNode(n, trace.Event{Kind: trace.KindResume})
	backlog := n.backlog
	n.backlog = nil
	for _, it := range backlog {
		h := s.push(0, it)
		if it.kind == itemTimer || it.kind == itemDevice {
			// Handlers of earlier backlog events may still cancel it.
			if i, ok := n.findTimer(TimerID(it.ref)); ok {
				n.timers[i].handle = h
			}
		}
	}
	return true
}

const noNode NodeID = trace.NoNode

func (s *Sim) lookup(id NodeID) *nodeState {
	if id < 0 || int(id) >= len(s.nodes) {
		return nil
	}
	return s.nodes[id]
}

func (s *Sim) mustLookup(id NodeID, op string) *nodeState {
	n := s.lookup(id)
	if n == nil {
		s.misuse(noNode, fmt.Sprintf("%s: unknown node %d", op, int(id)))
	}
	return n
}

func (s *Sim) scheduleBoot(n *nodeState) {
	n.status = StatusBooting
	n.boot = s.push(0, item{kind: itemBoot, node: n})
}

// push queues it after delay, saturating instead of overflowing.
func (s *Sim) push(delay time.Duration, it item) eventq.Handle {
	return s.pushAt(model.AddTime(s.now, max(delay, 0)), it)
}

// pushAt queues it at a time, or now if that has passed.
func (s *Sim) pushAt(at time.Duration, it item) eventq.Handle {
	return s.queue.Push(int64(max(at, s.now)), it)
}

func (s *Sim) send(n *nodeState, to NodeID, msg Message) {
	dst := s.lookup(to)
	if dst == nil {
		s.misuse(n.id, fmt.Sprintf("Send to unknown node %d", int(to)))
		return
	}
	if msg == nil {
		s.misuse(n.id, "Send of a nil message")
		return
	}
	digest, size, err := s.digest(msg)
	if err != nil {
		s.fail(&Failure{Kind: FailMisuse, Node: n.id, Err: err, Msg: fmt.Sprintf("Send of %T: %v", msg, err)})
		return
	}
	s.lastMsg++
	id := s.lastMsg
	name := messageName(msg)
	s.stats.Sent++
	s.emitNode(n, trace.Event{Kind: trace.KindSend, Peer: int(to), Ref: id, Name: name, Digest: digest})
	it := item{
		kind: itemMessage, node: dst, from: n.id, msg: msg,
		digest: digest, lamport: n.lamport, ref: id, name: name,
		sentAt: s.now, size: size, arrived: to == n.id,
	}
	if to == n.id {
		s.push(0, it)
		return
	}
	delays, reason := s.net.Route(Packet{ID: id, SentAt: s.now, From: n.id, To: to, Msg: msg, Size: size}, s.delayBuf[:0])
	s.delayBuf = delays
	if len(delays) == 0 {
		if reason == "" {
			reason = "lost"
		}
		s.stats.Dropped++
		s.emit(trace.Event{Kind: trace.KindDrop, Node: int(to), Peer: int(n.id), Ref: id, Name: name, Lamport: n.lamport, Detail: reason})
		return
	}
	s.stats.Duplicated += uint64(len(delays) - 1)
	for _, d := range delays {
		s.push(d, it)
	}
}

// digest returns the hash and the length of a message's canonical encoding.
func (s *Sim) digest(msg Message) (sum uint64, size int, err error) {
	b, err := canon.Append(s.encodeBuf[:0], msg)
	s.encodeBuf = b
	if err != nil {
		return 0, 0, err
	}
	return canon.Hash64(b), len(b), nil
}

func (s *Sim) misuse(id NodeID, msg string) {
	s.fail(&Failure{Kind: FailMisuse, Node: id, Msg: msg})
}

// fail records the first failure of the run; later ones are consequences.
func (s *Sim) fail(f *Failure) {
	if s.failure != nil {
		return
	}
	s.failure = f
	f.At = s.now
	e := trace.Event{Kind: trace.KindFailure, Node: int(f.Node), Peer: trace.NoNode, Name: string(f.Kind), Detail: f.Msg}
	if n := s.lookup(f.Node); n != nil {
		e.Lamport = n.lamport
	}
	s.emit(e)
	f.Seq = s.traceSeq
	s.ended = StopFailed
}

// emitNode emits an event that happens on n, ticking its logical clock. A zero
// Peer means none, except for sends and deliveries.
func (s *Sim) emitNode(n *nodeState, e trace.Event) {
	n.lamport++
	e.Lamport = n.lamport
	e.Node = int(n.id)
	if e.Kind != trace.KindSend && e.Kind != trace.KindDeliver {
		e.Peer = trace.NoNode
	}
	s.emit(e)
}

func (s *Sim) emit(e trace.Event) {
	s.traceSeq++
	e.Seq = s.traceSeq
	e.At = s.now
	s.hasher.Emit(e)
	if s.cfg.Trace != nil {
		s.cfg.Trace.Emit(e)
	}
}
