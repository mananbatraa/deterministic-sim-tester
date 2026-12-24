// Package register is a server that keeps named values, and clients that read,
// write and compare-and-swap them over a bad network. It is the smallest system
// that needs a linearizability checker: no single node ever sees anything wrong,
// only the clients together can tell.
//
// The correct version is linearizable although packets are lost and repeated, the
// server crashes and clients give up. Every [Bug] is a small mistake, in the
// server or in the way that the test keeps its records.
package register

import (
	"encoding/binary"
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
	// WriteBehind answers at once and stores the new value a moment later. A
	// crash between the two loses a write that was confirmed.
	WriteBehind
	// NoDedup carries out a request again when it arrives again. A late copy of
	// a write brings an old value back.
	NoDedup
	// ForgetSessions recognises repeated requests, but only until it crashes.
	ForgetSessions
	// CachedReads answers reads from a copy that is refreshed now and then.
	CachedReads
	// TimeoutIsFailure is a mistake of the test and not of the server: a client
	// that gets no answer records that nothing happened. The checker then blames a
	// correct server.
	TimeoutIsFailure
)

var bugs = [...]struct{ name, about string }{
	None:             {"none", "everything is correct"},
	WriteBehind:      {"write-behind", "answers a write before it is stored"},
	NoDedup:          {"no-dedup", "carries out a repeated request again"},
	ForgetSessions:   {"forget-sessions", "forgets in a crash which requests were done"},
	CachedReads:      {"cached-reads", "answers reads from a cache that can be stale"},
	TimeoutIsFailure: {"timeout-is-failure", "a mistake of the test: records a timeout as 'nothing happened'"},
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
func Bugs() []Bug {
	return []Bug{WriteBehind, NoDedup, ForgetSessions, CachedReads, TimeoutIsFailure}
}

// Initial is the value of every register that was never written.
const Initial = "0"

// Request asks the server to do something.
type Request struct {
	// Seq numbers the requests of a client from 1. A request that is sent again
	// keeps its number.
	Seq uint64
	// Call is what to do.
	Call history.Call
}

// Response answers a request.
type Response struct {
	// Seq is the number of the request.
	Seq uint64
	// Reply is the answer.
	Reply history.Reply
}

const (
	storeTag   = "store"
	storeEvery = 50 * time.Millisecond
	valueKey   = "value/"
	sessionKey = "session/"
)

// session is what the server knows about a client: its latest request and the
// answer to it.
type session struct {
	seq   uint64
	reply history.Reply
}

// Server keeps the registers in stable storage.
type Server struct {
	bug      Bug
	sessions map[sim.NodeID]session // only for ForgetSessions
	delayed  map[string]string      // only for WriteBehind: values not yet stored
	order    []string               // the keys of delayed
	cache    map[string]string      // only for CachedReads
}

// NewServer returns a server with a planted bug, or a correct one for None.
func NewServer(bug Bug) *Server {
	return &Server{
		bug: bug, sessions: map[sim.NodeID]session{},
		delayed: map[string]string{}, cache: map[string]string{},
	}
}

// Start starts the timer that some of the bugs need. All state is in stable
// storage, so there is nothing to recover.
func (s *Server) Start(ctx sim.Context) {
	if s.bug == WriteBehind || s.bug == CachedReads {
		ctx.SetTimer(storeEvery, storeTag)
	}
}

// Timer stores delayed writes and drops the cache.
func (s *Server) Timer(ctx sim.Context, _ sim.TimerID, _ string) {
	for _, key := range s.order {
		ctx.Stable().Put(valueKey+key, []byte(s.delayed[key]))
	}
	s.order = nil
	clear(s.delayed)
	clear(s.cache)
	ctx.SetTimer(storeEvery, storeTag)
}

func (s *Server) load(ctx sim.Context, key string) string {
	if v, ok := s.delayed[key]; ok {
		return v
	}
	if v, ok := ctx.Stable().Get(valueKey + key); ok {
		return string(v)
	}
	return Initial
}

func (s *Server) store(ctx sim.Context, key, value string) {
	if s.bug != WriteBehind {
		ctx.Stable().Put(valueKey+key, []byte(value))
		return
	}
	if _, ok := s.delayed[key]; !ok {
		s.order = append(s.order, key)
	}
	s.delayed[key] = value
}

// Receive carries out a request, once, and answers it. What the answer promises
// and the fact that it was given are stored before it leaves.
func (s *Server) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	req, ok := msg.(Request)
	if !ok {
		ctx.Failf("server received %T", msg)
		return
	}
	last := s.session(ctx, from)
	if s.bug == NoDedup {
		last = session{}
	}
	switch {
	case req.Seq < last.seq:
		return // the client has moved on, and must not be surprised now
	case req.Seq > last.seq:
		last = session{req.Seq, s.do(ctx, req.Call)}
		s.remember(ctx, from, last)
	}
	if ctx.Buggify("register: server forgets to answer") {
		return // the client asks again
	}
	ctx.Send(from, Response{Seq: last.seq, Reply: last.reply})
}

func (s *Server) do(ctx sim.Context, call history.Call) history.Reply {
	switch call.Do {
	case history.Read:
		if s.bug == CachedReads {
			if _, ok := s.cache[call.Key]; !ok {
				s.cache[call.Key] = s.load(ctx, call.Key)
			}
			return history.Reply{Value: s.cache[call.Key], OK: true}
		}
		return history.Reply{Value: s.load(ctx, call.Key), OK: true}
	case history.Write:
		s.store(ctx, call.Key, call.Value)
		return history.Reply{}
	case history.CAS:
		if s.load(ctx, call.Key) != call.Old {
			return history.Reply{}
		}
		s.store(ctx, call.Key, call.Value)
		return history.Reply{OK: true}
	default:
		ctx.Failf("server cannot %q", call.Do)
		return history.Reply{}
	}
}

func (s *Server) session(ctx sim.Context, client sim.NodeID) session {
	if s.bug == ForgetSessions {
		return s.sessions[client]
	}
	b, ok := ctx.Stable().Get(sessionKey + client.String())
	if !ok || len(b) < 9 {
		return session{}
	}
	return session{binary.BigEndian.Uint64(b), history.Reply{OK: b[8] == 1, Value: string(b[9:])}}
}

func (s *Server) remember(ctx sim.Context, client sim.NodeID, last session) {
	if s.bug == ForgetSessions {
		s.sessions[client] = last
		return
	}
	b := binary.BigEndian.AppendUint64(nil, last.seq)
	if last.reply.OK {
		b = append(b, 1)
	} else {
		b = append(b, 0)
	}
	ctx.Stable().Put(sessionKey+client.String(), append(b, last.reply.Value...))
}

// Workload says what a client does.
type Workload struct {
	// Keys are the registers to use.
	Keys []string
	// Think is the longest pause between two operations.
	Think time.Duration
	// Retry is when to send a request again, Timeout when to give up on it.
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

// Client does one random operation after the other and records what happens. A
// client has no storage and must not be restarted: it would number its requests
// from 1 again.
type Client struct {
	bug    Bug
	server sim.NodeID
	load   Workload
	rec    *history.Recorder

	req            Request
	op             int
	waiting        bool
	answered       int
	retry, timeout sim.TimerID
	seen           map[string]string // the value of each key as far as known
}

// NewClient returns a client that records its operations in rec.
func NewClient(bug Bug, server sim.NodeID, load Workload, rec *history.Recorder) *Client {
	return &Client{bug: bug, server: server, load: load, rec: rec, seen: map[string]string{}}
}

// Answered returns how many operations got an answer.
func (c *Client) Answered() int { return c.answered }

// Start begins with a pause.
func (c *Client) Start(ctx sim.Context) {
	if ctx.Incarnation() > 1 {
		ctx.Failf("a register client cannot be restarted")
		return
	}
	c.think(ctx)
}

func (c *Client) think(ctx sim.Context) {
	if ctx.Now() < c.load.Until {
		ctx.SetTimer(c.load.Gate.Wait()+ctx.Rand().Duration(0, c.load.Think), thinkTag)
	}
}

// Timer begins the next operation, sends a request again or gives up on it.
func (c *Client) Timer(ctx sim.Context, _ sim.TimerID, tag string) {
	switch tag {
	case thinkTag:
		c.begin(ctx)
	case retryTag:
		c.send(ctx)
	case timeoutTag:
		ctx.CancelTimer(c.retry)
		c.waiting = false
		if c.bug == TimeoutIsFailure {
			c.check(ctx, c.rec.Fail(c.op, "timeout"))
		} else {
			c.check(ctx, c.rec.Info(c.op, "timeout"))
		}
		c.think(ctx)
	}
}

func (c *Client) begin(ctx sim.Context) {
	call := history.Call{Key: rng.Pick(ctx.Rand(), c.load.Keys)}
	c.req.Seq++
	// Every value is written only once, so that a value tells where it is from.
	fresh := strconv.Itoa(int(ctx.ID())) + "." + strconv.FormatUint(c.req.Seq, 10)
	switch ctx.Rand().Intn(4) {
	case 0:
		call.Do, call.Value = history.Write, fresh
	case 1:
		call.Do, call.Old, call.Value = history.CAS, c.known(call.Key), fresh
	default:
		call.Do = history.Read
	}
	switch c.load.Gate.Next() {
	case target.Stop:
		return
	case target.Skip:
		c.think(ctx)
		return
	}
	c.req.Call = call
	c.op, c.waiting = c.rec.Invoke(int(ctx.ID()), call), true
	c.timeout = ctx.SetTimer(c.load.Timeout, timeoutTag)
	c.send(ctx)
}

func (c *Client) known(key string) string {
	if v, ok := c.seen[key]; ok {
		return v
	}
	return Initial
}

func (c *Client) send(ctx sim.Context) {
	ctx.Send(c.server, c.req)
	c.retry = ctx.SetTimer(c.load.Retry, retryTag)
}

// Receive takes the answer to the current request and ignores all others.
func (c *Client) Receive(ctx sim.Context, _ sim.NodeID, msg sim.Message) {
	resp, ok := msg.(Response)
	if !ok {
		ctx.Failf("client received %T", msg)
		return
	}
	if !c.waiting || resp.Seq != c.req.Seq {
		return
	}
	c.waiting = false
	c.answered++
	ctx.CancelTimer(c.retry)
	ctx.CancelTimer(c.timeout)
	c.check(ctx, c.rec.OK(c.op, resp.Reply))
	switch call := c.req.Call; {
	case call.Do == history.Read:
		c.seen[call.Key] = resp.Reply.Value
	case call.Do == history.Write || resp.Reply.OK:
		c.seen[call.Key] = call.Value
	}
	c.think(ctx)
}

func (c *Client) check(ctx sim.Context, err error) {
	if err != nil {
		ctx.Failf("the client keeps bad records: %v", err)
	}
}
