package tcp

import (
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// Tag is the tag of all timers of a [Stack].
const Tag = "tcp"

// firstEphemeral is the first of the ports that are handed out.
const firstEphemeral = 49152

// Stats counts what a [Stack] did.
type Stats struct {
	// Opened counts connections that were established, from either side.
	Opened uint64
	// Failed counts connections that broke.
	Failed uint64
	// Resent counts segments that were sent again.
	Resent uint64
	// Resets counts resets that were sent.
	Resets uint64
}

type listener struct {
	handle Handle
	port   uint16
}

// Stack holds the connections of one incarnation of a node. All methods with a
// [sim.Context] must be called in a callback of that node.
type Stack struct {
	cfg       Config
	last      Handle
	nextPort  uint16
	listeners []listener
	conns     []*conn // in the order in which they began
	events    []Event // not yet returned
	stats     Stats

	loop      []looped // on the way from the node to itself, in order
	loopTimer sim.TimerID
}

// looped is a segment that the node has sent to itself.
type looped struct {
	at  time.Duration
	seg Segment
}

// New returns a stack without connections.
func New(cfg Config) (*Stack, error) {
	if err := cfg.complete(); err != nil {
		return nil, err
	}
	return &Stack{cfg: cfg, nextPort: firstEphemeral}, nil
}

// Stats returns the counters.
func (s *Stack) Stats() Stats { return s.stats }

// Conns returns how many connections the stack knows, including those that are
// closed but not finished.
func (s *Stack) Conns() int { return len(s.conns) }

func (s *Stack) handle() Handle {
	s.last++
	return s.last
}

// freePort returns a port that nobody uses, or 0 if there is none.
func (s *Stack) freePort() uint16 {
	for range 1<<16 - firstEphemeral {
		port := s.nextPort
		if s.nextPort++; s.nextPort == 0 {
			s.nextPort = firstEphemeral
		}
		used := s.listener(port) != nil || slices.ContainsFunc(s.conns, func(c *conn) bool { return c.local == port })
		if !used {
			return port
		}
	}
	return 0
}

func (s *Stack) listener(port uint16) *listener {
	i := slices.IndexFunc(s.listeners, func(l listener) bool { return l.port == port })
	if i < 0 {
		return nil
	}
	return &s.listeners[i]
}

// Listen accepts connections on a port from now on. Port 0 picks a free one. It
// returns the port.
func (s *Stack) Listen(port uint16) (Handle, uint16, error) {
	if port == 0 {
		port = s.freePort()
	}
	if port == 0 || s.listener(port) != nil {
		return 0, 0, ErrPortInUse
	}
	l := listener{s.handle(), port}
	s.listeners = append(s.listeners, l)
	return l.handle, port, nil
}

// Unlisten ends a listener. Connections that were accepted go on.
func (s *Stack) Unlisten(h Handle) error {
	i := slices.IndexFunc(s.listeners, func(l listener) bool { return l.handle == h })
	if i < 0 {
		return ErrClosed
	}
	s.listeners = slices.Delete(s.listeners, i, i+1)
	return nil
}

// Dial begins a connection. It is ready when [Opened] comes, and [Failed] tells
// if that does not work out. It returns the local port.
func (s *Stack) Dial(ctx sim.Context, to sim.NodeID, port uint16) (Handle, uint16, error) {
	local := s.freePort()
	if local == 0 {
		return 0, 0, ErrPortInUse
	}
	c := s.add(ctx, &conn{dialer: true, state: synSent, peer: to, local: local, remote: port, dialerID: ctx.Rand().Uint64()})
	c.sendSyn(ctx)
	return c.handle, local, nil
}

func (s *Stack) add(ctx sim.Context, c *conn) *conn {
	c.s, c.handle = s, s.handle()
	c.heard, c.progress = ctx.Now(), ctx.Now()
	c.rto = s.cfg.Retransmit
	s.conns = append(s.conns, c)
	return c
}

func (s *Stack) find(h Handle) *conn {
	i := slices.IndexFunc(s.conns, func(c *conn) bool { return c.handle == h && !c.closed })
	if i < 0 {
		return nil
	}
	return s.conns[i]
}

// Write sends data. It returns how much of it fits into the buffer; if that is not
// all, [Writable] tells when to go on. The data is copied.
func (s *Stack) Write(ctx sim.Context, h Handle, data []byte) (int, error) {
	c := s.find(h)
	if c == nil || c.finished {
		return 0, ErrClosed
	}
	n := min(len(data), s.cfg.Buffer-len(c.out))
	c.blocked = n < len(data)
	if n > 0 {
		// Segments under way share the old part, which is never written to again.
		c.out = append(c.out, data[:n]...)
		c.push(ctx)
	}
	return n, nil
}

// Consumed says that the node is done with n bytes that it received, which makes
// room for more.
func (s *Stack) Consumed(ctx sim.Context, h Handle, n int) error {
	c := s.find(h)
	if c == nil || n < 0 || n > c.unread {
		return ErrClosed
	}
	c.unread -= n
	// Tell the other side if it may be waiting for that.
	few := min(s.cfg.SegmentSize, s.cfg.Buffer/2)
	if c.told < few && c.window() >= few && !c.ended {
		c.sendAck(ctx)
	}
	return nil
}

// CloseWrite ends the stream to the other side once everything has been sent. The
// other direction stays open.
func (s *Stack) CloseWrite(ctx sim.Context, h Handle) error {
	c := s.find(h)
	if c == nil || c.finished || c.state != established {
		return ErrClosed
	}
	c.finished = true
	c.push(ctx)
	return nil
}

// Close ends a connection. What was written is still sent, in the background. But
// as on Linux, if there is data that was received and not consumed, or if more arrives, the
// other side gets a reset, because that data is lost.
func (s *Stack) Close(ctx sim.Context, h Handle) error {
	c := s.find(h)
	if c == nil {
		return ErrClosed
	}
	c.closed = true
	switch {
	case c.state == synSent:
		c.drop(ctx) // an answer finds no connection and gets a reset
	case c.unread > 0:
		c.reset(ctx)
	default:
		c.finished = true
		c.push(ctx)
		c.settle(ctx)
	}
	return nil
}

// Shutdown closes everything, as an operating system does for a process that ends.
// What was written is still sent.
func (s *Stack) Shutdown(ctx sim.Context) {
	s.listeners = nil
	for _, c := range slices.Clone(s.conns) {
		if !c.closed {
			_ = s.Close(ctx, c.handle) // it exists
		}
	}
}

// Timer handles a timer of the node. It reports false if the timer is not one of the
// stack.
func (s *Stack) Timer(ctx sim.Context, id sim.TimerID) ([]Event, bool) {
	if id != 0 && id == s.loopTimer {
		s.loopTimer = 0
		for len(s.loop) > 0 && s.loop[0].at <= ctx.Now() {
			seg := s.loop[0].seg
			s.loop = s.loop[1:]
			s.receive(ctx, ctx.ID(), seg)
		}
		s.armLoop(ctx)
		return s.take(), true
	}
	i := slices.IndexFunc(s.conns, func(c *conn) bool { return c.timer == id })
	if id == 0 || i < 0 {
		return nil, false
	}
	c := s.conns[i]
	c.timer = 0
	c.tick(ctx)
	return s.take(), true
}

// Receive handles a message to the node. It reports false if the message is not a
// [Segment].
func (s *Stack) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) ([]Event, bool) {
	seg, ok := msg.(Segment)
	if !ok {
		return nil, false
	}
	s.receive(ctx, from, seg)
	return s.take(), true
}

func (s *Stack) take() []Event {
	events := s.events
	s.events = nil
	return events
}

func (s *Stack) receive(ctx sim.Context, from sim.NodeID, seg Segment) {
	i := slices.IndexFunc(s.conns, func(c *conn) bool {
		return c.peer == from && c.dialer == seg.ToDialer && c.dialerID == seg.Dialer
	})
	if i < 0 {
		switch l := s.listener(seg.To); {
		case seg.Kind == Reset:
		case seg.Kind == Syn && !seg.ToDialer && l != nil:
			c := s.add(ctx, &conn{
				state: synReceived, peer: from, local: seg.To, remote: seg.From, listener: l.handle,
				dialerID: seg.Dialer, acceptorID: ctx.Rand().Uint64() | 1, edge: uint64(seg.Window),
			})
			c.sendSyn(ctx)
		default:
			s.refuse(ctx, from, seg)
		}
		return
	}
	s.conns[i].receive(ctx, seg)
}

// refuse answers a segment that belongs to no connection.
func (s *Stack) refuse(ctx sim.Context, to sim.NodeID, seg Segment) {
	s.stats.Resets++
	s.send(ctx, to, Segment{Kind: Reset, ToDialer: !seg.ToDialer, Dialer: seg.Dialer, Acceptor: seg.Acceptor})
}

func (s *Stack) send(ctx sim.Context, to sim.NodeID, seg Segment) {
	if to != ctx.ID() {
		ctx.Send(to, seg)
		return
	}
	s.loop = append(s.loop, looped{ctx.Now() + s.cfg.Loopback, seg})
	s.armLoop(ctx)
}

func (s *Stack) armLoop(ctx sim.Context) {
	if s.loopTimer == 0 && len(s.loop) > 0 {
		s.loopTimer = ctx.SetTimer(s.loop[0].at-ctx.Now(), Tag)
	}
}

const farAway = time.Duration(1<<63 - 1)
