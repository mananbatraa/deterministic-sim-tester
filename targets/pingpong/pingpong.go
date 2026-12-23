// Package pingpong is the smallest useful protocol on the native engine: a
// client that gets numbered pings acknowledged, exactly once each, by a
// server that may crash and a network that may lose, repeat or reorder
// packets.
//
// It doubles as a tutorial. The client shows retry timers and surviving a
// crash; the server shows write-ahead persistence and deduplication.
package pingpong

import (
	"encoding/binary"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// Ping asks the server to count request Seq.
type Ping struct {
	// Seq numbers requests from 1.
	Seq uint64
}

// Pong confirms that request Seq was counted.
type Pong struct {
	// Seq is the request being confirmed.
	Seq uint64
}

const (
	retryTag = "retry"
	seqKey   = "seq"
)

func save(ctx sim.Context, v uint64) {
	ctx.Stable().Put(seqKey, binary.BigEndian.AppendUint64(nil, v))
}

func load(ctx sim.Context) uint64 {
	b, ok := ctx.Stable().Get(seqKey)
	if !ok || len(b) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

// Server counts pings. It must see sequence numbers in order, without gaps.
type Server struct {
	last uint64
}

// NewServer returns a server.
func NewServer() *Server { return &Server{} }

// Last returns the highest sequence number the server counted.
func (s *Server) Last() uint64 { return s.last }

// Start recovers the counter.
func (s *Server) Start(ctx sim.Context) { s.last = load(ctx) }

// Receive counts a new ping, durably, before confirming it. A repeated ping is
// confirmed again without being counted.
func (s *Server) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	ping, ok := msg.(Ping)
	if !ok {
		ctx.Failf("server received %T", msg)
		return
	}
	switch {
	case ping.Seq == s.last+1:
		s.last = ping.Seq
		save(ctx, s.last)
	case ping.Seq > s.last:
		ctx.Failf("ping %d arrived but only %d were counted", ping.Seq, s.last)
		return
	}
	if ctx.Buggify("pingpong: server forgets to answer") {
		return // the client asks again
	}
	ctx.Send(from, Pong(ping))
}

// Timer is unused.
func (s *Server) Timer(sim.Context, sim.TimerID, string) {}

// Client sends pings 1 to Count, one at a time, repeating each until it is
// confirmed.
type Client struct {
	server sim.NodeID
	count  uint64
	retry  time.Duration

	acked uint64
	timer sim.TimerID
}

// NewClient returns a client that gets count pings confirmed by server and
// repeats a ping after retry without an answer.
func NewClient(server sim.NodeID, count uint64, retry time.Duration) *Client {
	return &Client{server: server, count: count, retry: retry}
}

// Acked returns how many pings have been confirmed.
func (c *Client) Acked() uint64 { return c.acked }

// Done reports whether every ping has been confirmed.
func (c *Client) Done() bool { return c.acked >= c.count }

// Start resumes after the last ping known to be confirmed.
func (c *Client) Start(ctx sim.Context) {
	c.acked = load(ctx)
	c.next(ctx)
}

func (c *Client) next(ctx sim.Context) {
	if c.Done() {
		return
	}
	ctx.Send(c.server, Ping{Seq: c.acked + 1})
	retry := c.retry
	if ctx.Buggify("pingpong: client is impatient") {
		retry /= 10 // the answer is probably still on its way
	}
	c.timer = ctx.SetTimer(retry, retryTag)
}

// Receive moves on to the next ping. Late confirmations are ignored.
func (c *Client) Receive(ctx sim.Context, _ sim.NodeID, msg sim.Message) {
	pong, ok := msg.(Pong)
	if !ok {
		ctx.Failf("client received %T", msg)
		return
	}
	if pong.Seq != c.acked+1 {
		return
	}
	ctx.CancelTimer(c.timer)
	c.acked = pong.Seq
	save(ctx, c.acked)
	c.next(ctx)
}

// Timer repeats the outstanding ping.
func (c *Client) Timer(ctx sim.Context, _ sim.TimerID, _ string) { c.next(ctx) }
