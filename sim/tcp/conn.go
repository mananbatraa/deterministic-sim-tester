package tcp

import (
	"cmp"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

type state uint8

const (
	synSent     state = iota // waits for a SynAck
	synReceived              // waits for a sign that the SynAck has arrived
	established
	lingering // done, and only there to confirm the end once more
)

// conn is one side of a connection. All times are on the clock of the node.
type conn struct {
	s                    *Stack
	handle, listener     Handle
	dialer               bool
	state                state
	peer                 sim.NodeID
	local, remote        uint16
	dialerID, acceptorID uint64
	closed               bool // by the node, which wants to hear nothing more

	// Sending. The stream is numbered from 0; its end takes up a number, too.
	out      []byte // from una on
	una      uint64 // everything before is confirmed
	next     uint64 // what to send next
	edge     uint64 // the other side has room up to here
	finished bool   // nothing comes after out
	finSent  bool
	blocked  bool // a Write did not take everything
	repeats  int  // duplicate acknowledgements in a row
	recover  uint64
	rto      time.Duration
	resendAt time.Duration // for what is under way, and for probes
	progress time.Duration // when something was last confirmed, or began to wait for that

	// Receiving.
	got    uint64    // everything before has arrived
	early  []segment // what arrived ahead of something missing, sorted
	unread int       // what the node has not consumed
	told   int       // the window that the other side knows of
	finAt  uint64    // where the stream ends, if hasFin
	hasFin bool
	ended  bool // everything including the end has arrived

	heard  time.Duration // when anything arrived
	probe  time.Duration // when to ask for a sign of life next, if later than heard + KeepAlive
	doneAt time.Duration // when to forget a connection that lingers or is orphaned

	timer   sim.TimerID // zero if none is armed
	timerAt time.Duration
}

type segment struct {
	seq  uint64
	data []byte
}

func (c *conn) emit(e Event) {
	if !c.closed && c.state != synReceived { // the node does not know it yet
		e.Conn = c.handle
		c.s.events = append(c.s.events, e)
	}
}

// end returns the position after everything that there is to send.
func (c *conn) end() uint64 { return c.una + uint64(len(c.out)) }

// waiting reports whether something under way is not confirmed.
func (c *conn) waiting() bool { return c.next > c.una }

// stuck reports whether there is something to send, but nothing under way because the
// other side has no room.
func (c *conn) stuck() bool { return !c.waiting() && len(c.out) > 0 }

func (c *conn) window() int { return c.s.cfg.Buffer - c.unread }

func (c *conn) send(ctx sim.Context, seg Segment) {
	seg.ToDialer = !c.dialer
	seg.Dialer, seg.Acceptor = c.dialerID, c.acceptorID
	seg.Ack, seg.Window = c.got, c.window()
	if c.ended {
		seg.Ack++
	}
	c.told = seg.Window
	c.s.send(ctx, c.peer, seg)
}

func (c *conn) sendAck(ctx sim.Context) { c.send(ctx, Segment{Kind: Data, Seq: c.next}) }

// sendSyn sends the first packet of this side, and arranges for it to be sent again.
func (c *conn) sendSyn(ctx sim.Context) {
	kind := SynAck
	if c.dialer {
		kind = Syn
	}
	c.send(ctx, Segment{Kind: kind, From: c.local, To: c.remote})
	c.resendAt = ctx.Now() + c.rto
	c.arm(ctx)
}

// push sends what there is and what the other side has room for.
func (c *conn) push(ctx sim.Context) {
	if c.state != established {
		return // later
	}
	idle := !c.waiting()
	for !c.finSent && (c.next < min(c.end(), c.edge) || c.finished && c.next == c.end()) {
		n := int(min(c.end()-c.next, uint64(c.s.cfg.SegmentSize)))
		if c.next+uint64(n) > c.edge {
			n = int(c.edge - min(c.next, c.edge))
		}
		if n > 1 && ctx.Buggify("tcp: small segment") {
			n = ctx.Rand().IntRange(1, n-1)
		}
		c.sendRange(ctx, c.next, n)
	}
	if idle && (c.waiting() || c.stuck()) {
		c.rto = c.s.cfg.Retransmit
		c.resendAt, c.progress = ctx.Now()+c.rto, ctx.Now()
	}
	c.arm(ctx)
}

// sendRange sends n bytes from seq on, and the end of the stream if it follows.
func (c *conn) sendRange(ctx sim.Context, seq uint64, n int) {
	from := int(seq - c.una)
	to := from + n
	fin := c.finished && seq+uint64(n) == c.end()
	c.send(ctx, Segment{Kind: Data, Seq: seq, Fin: fin, Payload: c.out[from:to:to]})
	after := seq + uint64(n)
	if fin {
		after++
		c.finSent = true
	}
	c.next = max(c.next, after)
}

// resend sends the oldest segment again that is not confirmed.
func (c *conn) resend(ctx sim.Context) {
	c.s.stats.Resent++
	c.sendRange(ctx, c.una, int(min(uint64(c.s.cfg.SegmentSize), c.end()-c.una, c.next-c.una)))
}

// receive handles a segment of the connection.
func (c *conn) receive(ctx sim.Context, seg Segment) {
	if c.state == synSent {
		switch {
		case seg.Kind == Reset && seg.Acceptor == 0:
			c.fail(ctx, ErrRefused)
			return
		case seg.Kind != SynAck:
			return
		}
		c.acceptorID = seg.Acceptor
		c.open(ctx, seg, Event{Kind: Opened})
		c.sendAck(ctx)
		c.push(ctx)
		return
	}
	switch {
	case seg.Kind == Syn: // a copy
		if c.state == synReceived {
			c.send(ctx, Segment{Kind: SynAck, From: c.local, To: c.remote})
		}
		return
	case seg.Acceptor != c.acceptorID:
		// The other side means a connection that has the same origin, but is another
		// one, because one of the two was forgotten.
		if seg.Kind != Reset {
			c.s.refuse(ctx, c.peer, seg)
		}
		return
	case seg.Kind == Reset:
		c.fail(ctx, ErrReset)
		return
	case seg.Kind == SynAck: // a copy, so our answer may have been lost
		c.sendAck(ctx)
		return
	case c.state == synReceived:
		if c.s.listener(c.local) == nil {
			c.reset(ctx)
			return
		}
		c.open(ctx, seg, Event{Kind: Accepted, Listener: c.listener, Peer: c.peer, Port: c.remote})
	}
	c.heard, c.probe = ctx.Now(), 0
	c.confirmed(ctx, seg)
	if c.closed && (len(seg.Payload) > 0 && seg.Seq+uint64(len(seg.Payload)) > c.got) {
		c.reset(ctx) // nobody will ever read it
		return
	}
	c.take(seg)
	if len(seg.Payload) > 0 || seg.Fin || seg.Probe {
		c.sendAck(ctx)
	}
	c.push(ctx)
	c.settle(ctx)
}

func (c *conn) open(ctx sim.Context, seg Segment, e Event) {
	c.state = established
	c.s.stats.Opened++
	c.edge = max(c.edge, seg.Ack+uint64(seg.Window))
	c.heard, c.progress, c.rto = ctx.Now(), ctx.Now(), c.s.cfg.Retransmit
	c.emit(e)
}

// confirmed handles the acknowledgement in a segment.
func (c *conn) confirmed(ctx sim.Context, seg Segment) {
	edge := seg.Ack + uint64(seg.Window)
	switch {
	case seg.Ack > c.next || seg.Ack < c.una:
		return // old, or nonsense
	case seg.Ack > c.una:
		c.out = c.out[min(seg.Ack-c.una, uint64(len(c.out))):]
		c.una = seg.Ack
		if c.finSent && c.una == c.next {
			c.out = nil
		}
		c.repeats = 0
		c.rto = c.s.cfg.Retransmit
		c.progress, c.resendAt = ctx.Now(), ctx.Now()+c.rto
		if c.waiting() && c.una < c.recover {
			c.resend(ctx) // the next one that is missing
		}
		if c.blocked && len(c.out) <= c.s.cfg.Buffer/2 {
			c.blocked = false
			c.emit(Event{Kind: Writable})
		}
	case c.waiting() && len(seg.Payload) == 0 && !seg.Fin && edge == c.edge:
		c.repeats++
		if c.repeats == 3 {
			c.recover = c.next
			c.resend(ctx)
		}
	}
	c.edge = max(c.edge, edge)
}

// take puts the data of a segment in order.
func (c *conn) take(seg Segment) {
	after := seg.Seq + uint64(len(seg.Payload))
	if seg.Fin {
		c.hasFin, c.finAt = true, after
	}
	if len(seg.Payload) > 0 && after > c.got {
		i, _ := slices.BinarySearchFunc(c.early, seg.Seq, func(e segment, seq uint64) int { return cmp.Compare(e.seq, seq) })
		if i < len(c.early) && c.early[i].seq == seg.Seq {
			if len(c.early[i].data) < len(seg.Payload) {
				c.early[i].data = seg.Payload
			}
		} else {
			c.early = slices.Insert(c.early, i, segment{seg.Seq, seg.Payload})
		}
	}
	for len(c.early) > 0 && c.early[0].seq <= c.got {
		e := c.early[0]
		c.early = slices.Delete(c.early, 0, 1)
		if skip := c.got - e.seq; skip < uint64(len(e.data)) {
			data := e.data[skip:]
			c.got += uint64(len(data))
			c.unread += len(data)
			c.emit(Event{Kind: Received, Data: data})
		}
	}
	if c.hasFin && c.got == c.finAt && !c.ended {
		c.ended = true
		c.emit(Event{Kind: Ended})
	}
}

// settle looks at whether a connection that the node has closed is done.
func (c *conn) settle(ctx sim.Context) {
	if !c.closed || c.state != established || !c.finSent || c.waiting() {
		return
	}
	if c.ended {
		c.state = lingering
		c.doneAt = ctx.Now() + c.s.cfg.Linger
	} else if c.doneAt == 0 {
		c.doneAt = ctx.Now() + c.s.cfg.Timeout // the other side may never end
	}
	c.arm(ctx)
}

// tick does what has come due.
func (c *conn) tick(ctx sim.Context) {
	now, cfg := ctx.Now(), &c.s.cfg
	busy := c.state != lingering && (c.state != established || c.waiting() || c.stuck())
	silent := now - c.heard
	switch {
	case c.doneAt > 0 && now >= c.doneAt:
		if c.state != lingering {
			c.reset(ctx)
			return
		}
		c.drop(ctx)
		return
	case busy && !c.stuck() && now-c.progress >= cfg.Timeout,
		c.stuck() && silent >= cfg.Timeout && now-c.progress >= cfg.Timeout,
		!busy && c.asks() && silent >= cfg.KeepAlive+cfg.Timeout:
		c.fail(ctx, ErrTimeout)
		return
	case busy && now >= c.resendAt:
		c.rto = min(2*c.rto, cfg.MaxRetransmit)
		c.resendAt = now + c.rto
		switch {
		case c.state != established:
			c.s.stats.Resent++
			c.sendSyn(ctx)
		case c.waiting():
			c.recover, c.repeats = c.next, 0
			c.resend(ctx)
		default:
			c.send(ctx, Segment{Kind: Data, Seq: c.next, Probe: true})
		}
	case !busy && c.asks() && now >= max(c.heard+cfg.KeepAlive, c.probe):
		c.probe = now + max(cfg.Timeout/10, 1)
		c.send(ctx, Segment{Kind: Data, Seq: c.next, Probe: true})
	}
	c.arm(ctx)
}

// asks reports whether the connection needs signs of life from the other side. If both
// directions have ended there is nothing left to wait for.
func (c *conn) asks() bool { return c.state == established && (!c.ended || !c.finSent) }

// arm makes sure that a timer goes off when something comes due. A timer that is too
// early does no harm, so it is only replaced if it is too late.
func (c *conn) arm(ctx sim.Context) {
	cfg := &c.s.cfg
	at := farAway
	if c.doneAt > 0 {
		at = c.doneAt
	}
	switch {
	case c.state == lingering:
	case c.state != established || c.waiting():
		at = min(at, c.resendAt, c.progress+cfg.Timeout)
	case c.stuck():
		at = min(at, c.resendAt)
	case c.asks():
		at = min(at, max(c.heard+cfg.KeepAlive, c.probe), c.heard+cfg.KeepAlive+cfg.Timeout)
	}
	if at == farAway || c.timer != 0 && c.timerAt <= at {
		return
	}
	if c.timer != 0 {
		ctx.CancelTimer(c.timer)
	}
	c.timer, c.timerAt = ctx.SetTimer(at-ctx.Now(), Tag), at
}

// fail breaks the connection and tells the node.
func (c *conn) fail(ctx sim.Context, err error) {
	c.s.stats.Failed++
	c.emit(Event{Kind: Failed, Err: err})
	c.drop(ctx)
}

// reset breaks the connection and tells the other side. The node knows already.
func (c *conn) reset(ctx sim.Context) {
	c.s.stats.Failed++
	c.s.stats.Resets++
	c.send(ctx, Segment{Kind: Reset})
	c.drop(ctx)
}

// drop forgets the connection.
func (c *conn) drop(ctx sim.Context) {
	if c.timer != 0 {
		ctx.CancelTimer(c.timer)
		c.timer = 0
	}
	c.s.conns = slices.DeleteFunc(c.s.conns, func(o *conn) bool { return o == c })
}
