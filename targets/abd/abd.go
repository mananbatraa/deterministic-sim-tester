// Package abd is a register that is replicated without a leader, after Attiya,
// Bar-Noy and Dolev: every value carries a tag, and clients talk to a majority of
// the replicas.
//
// A write asks a majority for the largest tag, picks a larger one and stores the
// value at a majority. A read asks a majority for the value with the largest
// tag, and then stores that value at a majority itself before it returns it, so that
// no later read can miss it. That second half of a read looks superfluous, and is
// the first thing that people leave out. Every [Bug] is such a shortcut.
package abd

import (
	"cmp"
	"encoding/binary"
	"slices"
	"strconv"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

// Bug is a planted mistake.
type Bug uint8

// Planted bugs.
const (
	// None: everything is correct.
	None Bug = iota
	// NoWriteBack returns the value of a read without storing it at a majority.
	// While a write is under way, one read can see it and a later one not.
	NoWriteBack
	// SmallQuorum is content with one answer less than a majority, so that two
	// quorums need not have a replica in common.
	SmallQuorum
	// WallClock numbers writes by the writer's wall clock instead of asking for
	// the largest tag: last write wins, where last is what the clocks say.
	WallClock
	// AckBeforeStore keeps values in memory only. A crash takes a replica back
	// to what it knew at the beginning.
	AckBeforeStore
	// SharedTag leaves the number of the write out of the tag. When a client
	// gives up on a write and begins another, both can get the same tag, and the
	// replicas disagree for good about the value that belongs to it.
	SharedTag
)

var bugs = [...]struct{ name, about string }{
	None:           {"none", "everything is correct"},
	NoWriteBack:    {"no-write-back", "a read does not store what it returns at a majority"},
	SmallQuorum:    {"small-quorum", "one answer less than a majority is enough"},
	WallClock:      {"wall-clock", "the last write wins, and wall clocks decide which is last"},
	AckBeforeStore: {"ack-before-store", "replicas confirm what they only hold in memory"},
	SharedTag:      {"shared-tag", "two writes of a client can get the same tag"},
}

// String returns the bug's name.
func (b Bug) String() string {
	if int(b) < len(bugs) {
		return bugs[b].name
	}
	return "unknown"
}

// About says in one line what the bug does.
func (b Bug) About() string {
	if int(b) < len(bugs) {
		return bugs[b].about
	}
	return ""
}

// Bugs returns all planted bugs.
func Bugs() []Bug { return []Bug{NoWriteBack, SmallQuorum, WallClock, AckBeforeStore, SharedTag} }

// Initial is the value of every register that was never written.
const Initial = "0"

// Tag orders the writes to a register.
type Tag struct {
	// N is larger than that of every write that was complete before.
	N uint64
	// Client and Write tell concurrent writes apart: the writer, and its number
	// for the write.
	Client sim.NodeID
	Write  uint64
}

// Compare returns a negative number if t is smaller than u, zero if they are
// equal and a positive number if t is larger.
func (t Tag) Compare(u Tag) int {
	return cmp.Or(cmp.Compare(t.N, u.N), cmp.Compare(t.Client, u.Client), cmp.Compare(t.Write, u.Write))
}

// Versioned is a value with its tag.
type Versioned struct {
	// Tag is the tag of the write.
	Tag Tag
	// Value is what was written.
	Value string
}

// Query asks a replica for its value.
type Query struct {
	// Phase numbers the phases of a client. The answer repeats it.
	Phase uint64
	// Key names the register.
	Key string
}

// Store asks a replica to keep a value, unless it has a newer one.
type Store struct {
	// Phase numbers the phases of a client. The answer repeats it.
	Phase uint64
	// Key names the register.
	Key string
	// Data is the value.
	Data Versioned
}

// Answer answers a Query or a Store.
type Answer struct {
	// Phase is that of the question.
	Phase uint64
	// Data is what the replica has now.
	Data Versioned
}

// Replica keeps a copy of every register.
type Replica struct {
	bug    Bug
	memory map[string]Versioned // only for AckBeforeStore
}

// NewReplica returns a replica with a planted bug, or a correct one for None.
func NewReplica(bug Bug) *Replica { return &Replica{bug: bug, memory: map[string]Versioned{}} }

// Start does nothing: all state is in stable storage.
func (r *Replica) Start(sim.Context) {}

// Timer is unused.
func (r *Replica) Timer(sim.Context, sim.TimerID, string) {}

// Receive answers questions. It stores a value before it confirms it.
func (r *Replica) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	var phase uint64
	var key string
	switch m := msg.(type) {
	case Query:
		phase, key = m.Phase, m.Key
	case Store:
		phase, key = m.Phase, m.Key
		if m.Data.Tag.Compare(r.load(ctx, key).Tag) > 0 {
			r.store(ctx, key, m.Data)
		}
	default:
		ctx.Failf("replica received %T", msg)
		return
	}
	if ctx.Buggify("abd: replica forgets to answer") {
		return // the client asks again
	}
	ctx.Send(from, Answer{Phase: phase, Data: r.load(ctx, key)})
}

const tagSize = 3 * 8

func (r *Replica) load(ctx sim.Context, key string) Versioned {
	if r.bug == AckBeforeStore {
		if v, ok := r.memory[key]; ok {
			return v
		}
		return Versioned{Value: Initial}
	}
	b, ok := ctx.Stable().Get(key)
	if !ok || len(b) < tagSize {
		return Versioned{Value: Initial}
	}
	return Versioned{
		Tag: Tag{
			N:      binary.BigEndian.Uint64(b),
			Client: sim.NodeID(binary.BigEndian.Uint64(b[8:])),
			Write:  binary.BigEndian.Uint64(b[16:]),
		},
		Value: string(b[tagSize:]),
	}
}

func (r *Replica) store(ctx sim.Context, key string, v Versioned) {
	if r.bug == AckBeforeStore {
		r.memory[key] = v
		return
	}
	b := binary.BigEndian.AppendUint64(nil, v.Tag.N)
	b = binary.BigEndian.AppendUint64(b, uint64(v.Tag.Client))
	b = binary.BigEndian.AppendUint64(b, v.Tag.Write)
	ctx.Stable().Put(key, append(b, v.Value...))
}

// Workload says what a client does.
type Workload struct {
	// Keys are the registers to use.
	Keys []string
	// Think is the longest pause between two operations.
	Think time.Duration
	// Retry is when to ask the silent replicas again, Timeout when to give up.
	Retry, Timeout time.Duration
	// Until is when to stop, on the client's clock.
	Until time.Duration
	// Gate, if set, decides which operations are carried out.
	Gate *target.Gate
}

const (
	thinkTag   = "think"
	retryTag   = "retry"
	timeoutTag = "timeout"
)

// Client reads and writes at random and records what happens. All coordination is
// its job. It has no storage and must not be restarted: it would use its tags
// again.
type Client struct {
	bug      Bug
	replicas []sim.NodeID
	load     Workload
	rec      *history.Recorder

	call     history.Call
	op       int
	ops      uint64
	answered int

	phase          uint64
	asking         bool         // in the first phase
	ask            sim.Message  // the question of this phase
	heard          []sim.NodeID // who answered it
	best           Versioned    // the largest of the answers
	retry, timeout sim.TimerID
}

// NewClient returns a client that records its operations in rec.
func NewClient(bug Bug, replicas []sim.NodeID, load Workload, rec *history.Recorder) *Client {
	return &Client{bug: bug, replicas: replicas, load: load, rec: rec}
}

// Answered returns how many operations were completed.
func (c *Client) Answered() int { return c.answered }

// Start begins with a pause.
func (c *Client) Start(ctx sim.Context) {
	if ctx.Incarnation() > 1 {
		ctx.Failf("an abd client cannot be restarted")
		return
	}
	c.think(ctx)
}

func (c *Client) think(ctx sim.Context) {
	c.ask = nil
	if ctx.Now() < c.load.Until {
		ctx.SetTimer(c.load.Gate.Wait()+ctx.Rand().Duration(0, c.load.Think), thinkTag)
	}
}

// Timer begins an operation, asks again or gives up.
func (c *Client) Timer(ctx sim.Context, _ sim.TimerID, tag string) {
	switch tag {
	case thinkTag:
		c.begin(ctx)
	case retryTag:
		c.send(ctx)
	case timeoutTag:
		ctx.CancelTimer(c.retry)
		// The value may have reached some replicas, and a read may bring it to
		// the others at any time.
		c.check(ctx, c.rec.Info(c.op, "timeout"))
		c.think(ctx)
	}
}

func (c *Client) begin(ctx sim.Context) {
	c.ops++
	c.call = history.Call{Do: history.Read, Key: rng.Pick(ctx.Rand(), c.load.Keys)}
	if ctx.Rand().Chance(0.4) {
		c.call.Do = history.Write
		c.call.Value = strconv.Itoa(int(ctx.ID())) + "." + strconv.FormatUint(c.ops, 10)
	}
	switch c.load.Gate.Next() {
	case target.Stop:
		return
	case target.Skip:
		c.think(ctx)
		return
	}
	c.op = c.rec.Invoke(int(ctx.ID()), c.call)
	c.timeout = ctx.SetTimer(c.load.Timeout, timeoutTag)
	if c.bug == WallClock && c.call.Do == history.Write {
		c.second(ctx, Versioned{
			Tag:   Tag{N: uint64(ctx.Wall().UnixNano()), Client: ctx.ID(), Write: c.ops},
			Value: c.call.Value,
		})
		return
	}
	c.asking = true
	c.next(ctx, func(phase uint64) sim.Message { return Query{Phase: phase, Key: c.call.Key} })
}

// second begins the second phase: bring v to a majority.
func (c *Client) second(ctx sim.Context, v Versioned) {
	c.asking = false
	if ctx.Buggify("abd: client gives up in the middle of a store") {
		// One replica may get the value. Whether it counts is up to later reads.
		ctx.CancelTimer(c.timeout)
		c.phase++
		ctx.Send(rng.Pick(ctx.Rand(), c.replicas), Store{Phase: c.phase, Key: c.call.Key, Data: v})
		c.check(ctx, c.rec.Info(c.op, "gave up"))
		c.think(ctx)
		return
	}
	c.next(ctx, func(phase uint64) sim.Message { return Store{Phase: phase, Key: c.call.Key, Data: v} })
}

func (c *Client) next(ctx sim.Context, ask func(phase uint64) sim.Message) {
	c.phase++
	c.heard, c.best = nil, Versioned{}
	c.ask = ask(c.phase)
	c.send(ctx)
}

// send asks every replica that has not answered yet.
func (c *Client) send(ctx sim.Context) {
	for _, id := range c.replicas {
		if !slices.Contains(c.heard, id) {
			ctx.Send(id, c.ask)
		}
	}
	retry := c.load.Retry
	if ctx.Buggify("abd: client is impatient") {
		retry /= 10
	}
	c.retry = ctx.SetTimer(retry, retryTag)
}

func (c *Client) quorum() int {
	if c.bug == SmallQuorum {
		return len(c.replicas) / 2
	}
	return len(c.replicas)/2 + 1
}

// Receive collects answers until a majority has given one.
func (c *Client) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	a, ok := msg.(Answer)
	if !ok {
		ctx.Failf("client received %T", msg)
		return
	}
	if c.ask == nil || a.Phase != c.phase || slices.Contains(c.heard, from) {
		return
	}
	if len(c.heard) == 0 || a.Data.Tag.Compare(c.best.Tag) > 0 {
		c.best = a.Data
	}
	c.heard = append(c.heard, from)
	if len(c.heard) < c.quorum() {
		return
	}
	ctx.CancelTimer(c.retry)
	switch {
	case c.asking && c.call.Do == history.Write:
		tag := Tag{N: c.best.Tag.N + 1, Client: ctx.ID(), Write: c.ops}
		if c.bug == SharedTag {
			tag.Write = 0
		}
		c.second(ctx, Versioned{Tag: tag, Value: c.call.Value})
	case c.asking:
		c.call.Value = c.best.Value // what the read will return
		if c.bug == NoWriteBack {
			c.finish(ctx)
			return
		}
		c.second(ctx, c.best)
	default:
		c.finish(ctx)
	}
}

func (c *Client) finish(ctx sim.Context) {
	ctx.CancelTimer(c.timeout)
	var reply history.Reply
	if c.call.Do == history.Read {
		reply = history.Reply{Value: c.call.Value, OK: true}
	}
	c.answered++
	c.check(ctx, c.rec.OK(c.op, reply))
	c.think(ctx)
}

func (c *Client) check(ctx sim.Context, err error) {
	if err != nil {
		ctx.Failf("the client keeps bad records: %v", err)
	}
}
