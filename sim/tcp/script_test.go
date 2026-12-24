package tcp_test

import (
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sim/tcp"
)

const ms = time.Millisecond

// wire is the other side of a connection, played by hand. It notes what the stack sends, and
// when.
type wire struct {
	got    []tcp.Segment
	at     []time.Duration // when it was sent: every packet takes 1 ms
	answer func(ctx sim.Context, from sim.NodeID, seg tcp.Segment)
	// dialer and acceptor are the numbers of the connection.
	dialer, acceptor uint64
}

func (w *wire) Start(sim.Context)                      {}
func (w *wire) Timer(sim.Context, sim.TimerID, string) {}
func (w *wire) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	seg := msg.(tcp.Segment)
	w.got, w.at = append(w.got, seg), append(w.at, ctx.Now()-ms)
	if w.answer != nil {
		w.answer(ctx, from, seg)
	}
}

// since returns what the stack has sent from a time on.
func (w *wire) since(from time.Duration) (list []tcp.Segment) {
	for i, at := range w.at {
		if at >= from {
			list = append(list, w.got[i])
		}
	}
	return list
}

// script is a run in which one side of the connection is a [wire].
type script struct {
	*sim.Sim
	t     *testing.T
	stack *host
	wire  *wire
	conn  tcp.Handle
	dials bool // whether the stack is the dialer
}

const acceptorID = 77

// newScript begins a connection at the time 0. If the stack dials, the wire accepts with
// a window of so many bytes; otherwise the wire dials.
func newScript(t *testing.T, cfg tcp.Config, dials bool, window int) *script {
	t.Helper()
	network, err := net.New(net.Config{Default: lan()})
	if err != nil {
		t.Fatal(err)
	}
	s := &script{t: t, dials: dials, wire: &wire{acceptor: acceptorID}}
	if s.Sim, err = sim.New(sim.Config{Seed: 1, Network: network, MaxTime: 10 * time.Minute}); err != nil {
		t.Fatal(err)
	}
	s.stack = &host{cfg: cfg, boot: listen, on: func(_ sim.Context, _ *host, e tcp.Event) {
		if e.Kind == tcp.Opened || e.Kind == tcp.Accepted {
			s.conn = e.Conn
		}
	}}
	addWire := func() { s.AddNode("wire", func(sim.NodeID) sim.Node { return s.wire }) }
	addStack := func() { s.AddNode("stack", func(sim.NodeID) sim.Node { return s.stack }) }
	if dials {
		s.stack.boot = dial // node 0
		s.wire.answer = func(ctx sim.Context, from sim.NodeID, seg tcp.Segment) {
			if seg.Kind == tcp.Syn {
				s.wire.dialer = seg.Dialer
				ctx.Send(from, tcp.Segment{Kind: tcp.SynAck, ToDialer: true, Dialer: seg.Dialer, Acceptor: acceptorID, Window: window})
			}
		}
		addWire()
		addStack()
		return s
	}
	s.wire.dialer = 5
	s.wire.answer = func(_ sim.Context, _ sim.NodeID, seg tcp.Segment) {
		if seg.Kind == tcp.SynAck {
			s.wire.acceptor = seg.Acceptor
		}
	}
	addStack()
	addWire()
	s.play(0, tcp.Segment{Kind: tcp.Syn, From: 1000, To: port, Window: window})
	return s
}

// play sends a segment from the wire. The numbers of the connection are filled in, unless
// the segment has others.
func (s *script) play(at time.Duration, seg tcp.Segment) {
	from, to := sim.NodeID(0), sim.NodeID(1)
	if !s.dials {
		from, to = to, from
	}
	s.Invoke(at, from, "wire", func(ctx sim.Context, _ sim.Node) {
		seg.ToDialer = s.dials
		if seg.Dialer == 0 {
			seg.Dialer = s.wire.dialer
		}
		if seg.Acceptor == 0 && seg.Kind != tcp.Syn {
			seg.Acceptor = s.wire.acceptor
		}
		ctx.Send(to, seg)
	})
}

func (s *script) do(at time.Duration, fn func(ctx sim.Context, st *tcp.Stack)) {
	id := sim.NodeID(0)
	if s.dials {
		id = 1
	}
	s.Invoke(at, id, "stack", func(ctx sim.Context, _ sim.Node) { fn(ctx, s.stack.stack) })
}

func (s *script) write(at time.Duration, n int) {
	s.do(at, func(ctx sim.Context, st *tcp.Stack) {
		if k, err := st.Write(ctx, s.conn, pattern(n)); k != n || err != nil {
			ctx.Failf("write: %d, %v", k, err)
		}
	})
}

// runTo ends the run at a time.
func (s *script) runTo(end time.Duration) {
	s.t.Helper()
	s.At(end, "stop", s.Stop)
	if res := s.Run(); res.Failure != nil {
		s.t.Fatal(res.Failure)
	}
}

// wantData checks the data that the stack has sent from a time on: pairs of position and length.
func (s *script) wantData(from time.Duration, want ...[2]int) {
	s.t.Helper()
	var got [][2]int
	for _, seg := range s.wire.since(from) {
		if len(seg.Payload) > 0 {
			got = append(got, [2]int{int(seg.Seq), len(seg.Payload)})
		}
	}
	if len(got) != len(want) {
		s.t.Fatalf("sent %v, want %v", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			s.t.Fatalf("sent %v, want %v", got, want)
		}
	}
}

func (s *script) wantEvents(events ...string) {
	s.t.Helper()
	if got, want := strings.Join(s.stack.events, ", "), strings.Join(events, ", "); got != want {
		s.t.Errorf("events %q, want %q", got, want)
	}
}

func TestSendsNoMoreThanThereIsRoomFor(t *testing.T) {
	s := newScript(t, tcp.Config{SegmentSize: 80}, true, 100)
	s.write(10*ms, 300)
	s.play(20*ms, tcp.Segment{Kind: tcp.Data, Ack: 100, Window: 100})
	s.runTo(30 * ms)
	s.wantData(0, [2]int{0, 80}, [2]int{80, 20}, [2]int{100, 80}, [2]int{180, 20})
}

// An old acknowledgement that arrives late does not take back room.
func TestTheWindowDoesNotShrink(t *testing.T) {
	s := newScript(t, tcp.Config{}, true, 100)
	s.write(10*ms, 100)
	s.play(20*ms, tcp.Segment{Kind: tcp.Data, Ack: 100, Window: 200})
	s.play(25*ms, tcp.Segment{Kind: tcp.Data, Ack: 100})
	s.write(30*ms, 200)
	s.runTo(35 * ms)
	s.wantData(30*ms, [2]int{100, 200})
}

func TestFastRetransmit(t *testing.T) {
	s := newScript(t, tcp.Config{SegmentSize: 100}, true, 1000)
	s.write(10*ms, 500)
	for i := range 5 { // the first segment is lost, and the third
		s.play(time.Duration(20+i)*ms, tcp.Segment{Kind: tcp.Data, Window: 1000})
	}
	s.play(40*ms, tcp.Segment{Kind: tcp.Data, Ack: 200, Window: 800})
	s.play(50*ms, tcp.Segment{Kind: tcp.Data, Ack: 500, Window: 500})
	s.runTo(time.Second)
	s.wantData(11*ms, [2]int{0, 100}, [2]int{200, 100})
	if at := s.wire.at[len(s.wire.at)-2:]; at[0] != 23*ms || at[1] != 41*ms {
		t.Errorf("sent again at %v, want it after the third copy and at once after the partial acknowledgement", at)
	}
}

func TestRetransmitsLessAndLessOften(t *testing.T) {
	s := newScript(t, tcp.Config{Retransmit: 100 * ms, MaxRetransmit: 400 * ms, Timeout: 2 * time.Second}, true, 1000)
	s.write(time.Second, 10)
	s.runTo(5 * time.Second)
	var got []time.Duration
	for i, seg := range s.wire.got {
		if len(seg.Payload) > 0 {
			got = append(got, s.wire.at[i]/ms)
		}
	}
	want := []time.Duration{1000, 1100, 1300, 1700, 2100, 2500, 2900}
	if len(got) != len(want) {
		t.Fatalf("sent at %d ms, want %d", got, want)
	}
	for i := range got {
		if got[i] != want[i] {
			t.Fatalf("sent at %d ms, want %d", got, want)
		}
	}
	s.wantEvents("opened", "failed: connection timed out")
}

// A receiver without room may take as long as it wants, but only if it is still there.
func TestAFullReceiver(t *testing.T) {
	cfg := tcp.Config{Timeout: 5 * time.Second}
	for _, alive := range []bool{true, false} {
		s := newScript(t, cfg, true, 0)
		accept := s.wire.answer
		probes := 0
		s.wire.answer = func(ctx sim.Context, from sim.NodeID, seg tcp.Segment) {
			accept(ctx, from, seg)
			if seg.Probe {
				if probes++; alive {
					ctx.Send(from, tcp.Segment{Kind: tcp.Data, ToDialer: true, Dialer: seg.Dialer, Acceptor: seg.Acceptor})
				}
			}
		}
		s.write(10*ms, 10)
		s.runTo(time.Minute)
		s.wantData(0)
		if alive {
			s.wantEvents("opened")
		} else {
			s.wantEvents("opened", "failed: connection timed out")
		}
		if probes < 3 {
			t.Errorf("only %d probes", probes)
		}
	}
}

func TestSegmentsOfOtherConnections(t *testing.T) {
	s := newScript(t, tcp.Config{}, true, 1000)
	s.play(10*ms, tcp.Segment{Kind: tcp.Reset, Acceptor: 1})                       // for an older one with the same origin
	s.play(20*ms, tcp.Segment{Kind: tcp.Data, Acceptor: 2, Payload: []byte("no")}) // gets a reset
	s.play(30*ms, tcp.Segment{Kind: tcp.SynAck})                                   // a copy: our acknowledgement may be lost
	s.play(40*ms, tcp.Segment{Kind: tcp.Data, Payload: []byte("yes")})
	s.runTo(50 * ms)
	s.wantEvents("opened", "received")
	if data := string(s.stack.data[s.conn]); data != "yes" {
		t.Errorf("received %q", data)
	}
	got := s.wire.since(10 * ms)
	if len(got) != 3 || got[0].Kind != tcp.Reset || got[0].Acceptor != 2 || got[1].Kind != tcp.Data || got[2].Ack != 3 {
		t.Errorf("answers %+v", got)
	}
}

// A reset that names an acceptor cannot be about a connection that has none yet.
func TestAnOldResetDoesNotRefuse(t *testing.T) {
	s := newScript(t, tcp.Config{}, true, 1000)
	accept := s.wire.answer
	s.wire.answer = func(ctx sim.Context, from sim.NodeID, seg tcp.Segment) {
		if seg.Kind == tcp.Syn {
			ctx.Send(from, tcp.Segment{Kind: tcp.Reset, ToDialer: true, Dialer: seg.Dialer, Acceptor: 3})
		}
		accept(ctx, from, seg)
	}
	s.runTo(50 * ms)
	s.wantEvents("opened")
}

func TestTheListenerIsGoneBeforeTheHandshakeEnds(t *testing.T) {
	s := newScript(t, tcp.Config{}, false, 1000)
	s.do(5*ms, func(ctx sim.Context, st *tcp.Stack) {
		if err := st.Unlisten(1); err != nil {
			ctx.Failf("%v", err)
		}
	})
	s.play(10*ms, tcp.Segment{Kind: tcp.Data})
	s.runTo(20 * ms)
	s.wantEvents()
	if got := s.wire.since(10 * ms); len(got) != 1 || got[0].Kind != tcp.Reset {
		t.Errorf("answers %+v, want a reset", got)
	}
	if n := s.stack.stack.Conns(); n != 0 {
		t.Errorf("%d connections are left", n)
	}
}

func TestDataForAClosedConnection(t *testing.T) {
	s := newScript(t, tcp.Config{}, false, 1000)
	s.play(10*ms, tcp.Segment{Kind: tcp.Data})
	s.do(20*ms, func(ctx sim.Context, st *tcp.Stack) {
		if err := st.Close(ctx, s.conn); err != nil {
			ctx.Failf("%v", err)
		}
	})
	s.play(30*ms, tcp.Segment{Kind: tcp.Data, Ack: 1, Window: 1000, Payload: []byte("too late")})
	s.runTo(40 * ms)
	if got := s.wire.since(30 * ms); len(got) != 1 || got[0].Kind != tcp.Reset {
		t.Errorf("answers %+v, want a reset", got)
	}
}

// A segment that is sent again can hold more than the first time.
func TestReassembly(t *testing.T) {
	s := newScript(t, tcp.Config{}, false, 1000)
	all := pattern(50)
	piece := func(at time.Duration, from, to int) {
		s.play(at, tcp.Segment{Kind: tcp.Data, Seq: uint64(from), Payload: all[from:to]})
	}
	piece(10*ms, 10, 15)
	piece(11*ms, 10, 30)
	piece(12*ms, 10, 12) // shorter again
	piece(13*ms, 40, 50)
	piece(14*ms, 0, 10)
	piece(15*ms, 25, 45) // overlaps on both sides
	s.runTo(20 * ms)
	if got := s.stack.data[s.conn]; string(got) != string(all) {
		t.Errorf("received %v", got)
	}
	var acks []uint64
	for _, seg := range s.wire.since(10 * ms) {
		acks = append(acks, seg.Ack)
	}
	if len(acks) != 6 || acks[3] != 0 || acks[4] != 30 || acks[5] != 50 {
		t.Errorf("acknowledged %v", acks)
	}
}

// Two connections from the same origin differ in the number that the acceptor gives, or the leftovers
// of the first one could end up in the second.
func TestEveryAcceptedConnectionHasItsOwnNumber(t *testing.T) {
	s := newScript(t, tcp.Config{}, false, 1000)
	s.play(10*ms, tcp.Segment{Kind: tcp.Reset})
	s.play(20*ms, tcp.Segment{Kind: tcp.Syn, From: 1000, To: port, Window: 1000})
	s.runTo(30 * ms)
	if len(s.wire.got) != 2 || s.wire.got[0].Kind != tcp.SynAck || s.wire.got[1].Kind != tcp.SynAck || s.wire.got[0].Acceptor == s.wire.got[1].Acceptor {
		t.Errorf("answers %+v", s.wire.got)
	}
}

// A sender that has filled the buffer hears when there is room again, but not of every byte.
func TestTellsWhenThereIsRoomAgain(t *testing.T) {
	s := newScript(t, tcp.Config{SegmentSize: 100, Buffer: 1000}, false, 1000)
	s.stack.hold = true
	s.play(10*ms, tcp.Segment{Kind: tcp.Data, Payload: pattern(1000)})
	consume := func(at time.Duration, n int) {
		s.do(at, func(ctx sim.Context, st *tcp.Stack) {
			if err := st.Consumed(ctx, s.conn, n); err != nil {
				ctx.Failf("%v", err)
			}
		})
	}
	consume(20*ms, 60)
	consume(30*ms, 60)
	consume(40*ms, 500)
	s.runTo(50 * ms)
	got := s.wire.since(10 * ms)
	if len(got) != 2 || got[0].Window != 0 || got[1].Window != 120 || s.wire.at[len(s.wire.at)-1] != 30*ms {
		t.Errorf("sent %+v", got)
	}
}
