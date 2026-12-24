package tcp_test

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sim/tcp"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

const port = 80

// host is a node with a stack. on is called for every event.
type host struct {
	cfg    tcp.Config
	stack  *tcp.Stack
	boot   func(ctx sim.Context, h *host)
	on     func(ctx sim.Context, h *host, e tcp.Event)
	events []string
	data   map[tcp.Handle][]byte
	hold   bool // do not consume
}

func (h *host) Start(ctx sim.Context) {
	var err error
	if h.stack, err = tcp.New(h.cfg); err != nil {
		panic(err)
	}
	h.data = map[tcp.Handle][]byte{}
	if h.boot != nil {
		h.boot(ctx, h)
	}
}

func (h *host) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	events, ok := h.stack.Receive(ctx, from, msg)
	if !ok {
		ctx.Failf("not a segment: %T", msg)
	}
	h.handle(ctx, events)
}

func (h *host) Timer(ctx sim.Context, id sim.TimerID, tag string) {
	events, ok := h.stack.Timer(ctx, id)
	if ok != (tag == tcp.Tag) {
		ctx.Failf("the stack says %v about a timer with the tag %q", ok, tag)
	}
	h.handle(ctx, events)
}

var names = map[tcp.EventKind]string{
	tcp.Opened: "opened", tcp.Accepted: "accepted", tcp.Received: "received",
	tcp.Ended: "ended", tcp.Writable: "writable", tcp.Failed: "failed",
}

func (h *host) handle(ctx sim.Context, events []tcp.Event) {
	for _, e := range events {
		text := names[e.Kind]
		if e.Err != nil {
			text += ": " + e.Err.Error()
		}
		h.events = append(h.events, text)
		if e.Kind == tcp.Received {
			h.data[e.Conn] = append(h.data[e.Conn], e.Data...)
			if !h.hold {
				if err := h.stack.Consumed(ctx, e.Conn, len(e.Data)); err != nil {
					ctx.Failf("consumed: %v", err)
				}
			}
		}
		if h.on != nil {
			h.on(ctx, h, e)
		}
	}
}

func listen(ctx sim.Context, h *host) {
	if _, _, err := h.stack.Listen(port); err != nil {
		ctx.Failf("listen: %v", err)
	}
}

func dial(ctx sim.Context, h *host) {
	if _, _, err := h.stack.Dial(ctx, 0, port); err != nil {
		ctx.Failf("dial: %v", err)
	}
}

// pair is a run with a server, node 0, and a client, node 1.
type pair struct {
	*sim.Sim
	t              *testing.T
	server, client *host
	conn, accepted tcp.Handle
	rec            trace.Recorder
}

func newPair(t *testing.T, cfg tcp.Config, link net.LinkConfig) *pair {
	t.Helper()
	network, err := net.New(net.Config{Default: link})
	if err != nil {
		t.Fatal(err)
	}
	p := &pair{t: t}
	if p.Sim, err = sim.New(sim.Config{Seed: 1, Network: network, MaxTime: 10 * time.Minute, Trace: &p.rec}); err != nil {
		t.Fatal(err)
	}
	p.AddNode("server", func(sim.NodeID) sim.Node {
		p.server = &host{cfg: cfg, boot: listen, on: func(_ sim.Context, _ *host, e tcp.Event) {
			if e.Kind == tcp.Accepted {
				p.accepted = e.Conn
			}
		}}
		return p.server
	})
	p.AddNode("client", func(sim.NodeID) sim.Node {
		p.client = &host{cfg: cfg, boot: dial, on: func(_ sim.Context, _ *host, e tcp.Event) {
			if e.Kind == tcp.Opened {
				p.conn = e.Conn
			}
		}}
		return p.client
	})
	return p
}

func (p *pair) at(at time.Duration, id sim.NodeID, fn func(ctx sim.Context, h *host)) {
	p.Invoke(at, id, "test", func(ctx sim.Context, n sim.Node) { fn(ctx, n.(*host)) })
}

// write sends data and expects that there is room for it.
func (p *pair) write(at time.Duration, id sim.NodeID, data string) {
	p.at(at, id, func(ctx sim.Context, h *host) {
		conn := p.conn
		if id == 0 {
			conn = p.accepted
		}
		if n, err := h.stack.Write(ctx, conn, []byte(data)); n != len(data) || err != nil {
			ctx.Failf("write: %d, %v", n, err)
		}
	})
}

func (p *pair) run() sim.Result {
	p.t.Helper()
	res := p.Run()
	if res.Failure != nil {
		p.t.Fatal(res.Failure)
	}
	return res
}

func (p *pair) want(h *host, events ...string) {
	p.t.Helper()
	if !slices.Equal(h.events, events) {
		p.t.Errorf("events %q, want %q", h.events, events)
	}
}

func lan() net.LinkConfig {
	return net.LinkConfig{Latency: net.Latency{Base: time.Millisecond}}
}

// block cuts all links between two times.
func (p *pair) block(from, to time.Duration) {
	n, _ := net.Of(p.Sim)
	p.At(from, "cut", func() {
		id, err := n.Inject(net.Fault{Name: "cut", Everywhere: true, Block: true})
		if err != nil {
			p.t.Error(err)
		}
		if to > 0 {
			p.At(to, "heal", func() { n.Clear(id) })
		}
	})
}

func TestAConversation(t *testing.T) {
	p := newPair(t, tcp.Config{}, lan())
	p.write(time.Second, 1, "hello")
	p.write(2*time.Second, 0, "welcome")
	p.at(3*time.Second, 1, func(ctx sim.Context, h *host) {
		if err := h.stack.CloseWrite(ctx, p.conn); err != nil {
			ctx.Failf("%v", err)
		}
		if _, err := h.stack.Write(ctx, p.conn, []byte("x")); !errors.Is(err, tcp.ErrClosed) {
			ctx.Failf("a write after CloseWrite gave %v", err)
		}
		if err := h.stack.CloseWrite(ctx, p.conn); !errors.Is(err, tcp.ErrClosed) {
			ctx.Failf("a second CloseWrite gave %v", err)
		}
	})
	p.write(4*time.Second, 0, " back") // the other direction is still open
	for id := range sim.NodeID(2) {
		p.at(5*time.Second, id, func(ctx sim.Context, h *host) {
			h.stack.Shutdown(ctx)
			if h.stack.Conns() != 1 {
				ctx.Failf("the end of the connection is not sent")
			}
		})
	}
	res := p.run()
	p.want(p.server, "accepted", "received", "ended")
	p.want(p.client, "opened", "received", "received")
	if got := string(p.server.data[p.accepted]); got != "hello" {
		t.Errorf("the server got %q", got)
	}
	if got := string(p.client.data[p.conn]); got != "welcome back" {
		t.Errorf("the client got %q", got)
	}
	if res.Reason != sim.StopIdle || p.server.stack.Conns()+p.client.stack.Conns() != 0 {
		t.Errorf("the connection never ends: %v, %d and %d are left", res.Reason, p.server.stack.Conns(), p.client.stack.Conns())
	}
	if s := p.server.stack.Stats(); s != (tcp.Stats{Opened: 1}) {
		t.Errorf("server: %+v", s)
	}
}

func TestNobodyListens(t *testing.T) {
	p := newPair(t, tcp.Config{}, lan())
	p.at(0, 1, func(ctx sim.Context, h *host) {
		if _, _, err := h.stack.Dial(ctx, 0, 81); err != nil {
			ctx.Failf("%v", err)
		}
		h.stack.Shutdown(ctx) // only the first one, which is not open yet, and this one
	})
	p.at(time.Second, 1, func(ctx sim.Context, h *host) {
		if _, _, err := h.stack.Dial(ctx, 0, 81); err != nil {
			ctx.Failf("%v", err)
		}
	})
	if res := p.run(); res.Reason != sim.StopIdle {
		t.Error(res.Reason)
	}
	p.want(p.client, "failed: connection refused")
	p.want(p.server)
	if n := p.server.stack.Conns(); n != 0 {
		t.Errorf("%d connections are left", n)
	}
}

func TestDialTimesOut(t *testing.T) {
	p := newPair(t, tcp.Config{Timeout: 5 * time.Second}, lan())
	p.block(0, 0)
	res := p.run()
	p.want(p.client, "failed: connection timed out")
	if res.Reason != sim.StopIdle || res.Time != 5*time.Second {
		t.Errorf("ended with %v at %v", res.Reason, res.Time)
	}
	// After 0, 200 ms, 600 ms, 1.4 s, 3 s; then the limit is reached.
	if n := p.client.stack.Stats().Resent; n != 4 {
		t.Errorf("tried %d times again", n)
	}
}

func TestDialSurvivesAShortPartition(t *testing.T) {
	p := newPair(t, tcp.Config{}, lan())
	p.block(0, 10*time.Second)
	p.write(20*time.Second, 1, "x")
	p.At(30*time.Second, "stop", p.Stop)
	p.run()
	p.want(p.client, "opened")
	p.want(p.server, "accepted", "received")
}

func TestARestartedPeerResets(t *testing.T) {
	p := newPair(t, tcp.Config{}, lan())
	p.At(time.Second, "crash", func() { p.Crash(0) })
	p.At(2*time.Second, "restart", func() { p.Restart(0) })
	p.write(3*time.Second, 1, "anybody there?")
	if res := p.run(); res.Reason != sim.StopIdle {
		t.Error(res.Reason)
	}
	p.want(p.client, "opened", "failed: connection reset by peer")
	p.want(p.server)
}

// Nobody sends anything, so only the probes notice that the other side is gone.
func TestKeepAlive(t *testing.T) {
	for _, restart := range []bool{true, false} {
		p := newPair(t, tcp.Config{}, lan())
		p.At(time.Minute, "crash", func() { p.Crash(0) })
		want := "failed: connection timed out"
		if restart {
			p.At(time.Minute, "restart", func() { p.Restart(0) })
			want = "failed: connection reset by peer"
		}
		res := p.run()
		p.want(p.client, "opened", want)
		if limit := 46 * time.Second; res.Time < time.Minute || res.Time > time.Minute+limit {
			t.Errorf("noticed at %v", res.Time)
		}
	}
	quiet := newPair(t, tcp.Config{}, lan())
	if res := quiet.run(); res.Reason != sim.StopMaxTime {
		t.Errorf("a healthy connection ended: %v", res.Reason)
	}
	if n := len(quiet.rec.Events); n > 1000 {
		t.Errorf("%d events for an idle connection", n)
	}
}

func TestDataThatIsNotConfirmedTimesOut(t *testing.T) {
	p := newPair(t, tcp.Config{Timeout: 10 * time.Second}, lan())
	p.block(time.Second, 0)
	p.write(2*time.Second, 1, "lost")
	p.at(12*time.Second-1, 1, func(ctx sim.Context, h *host) {
		if h.stack.Conns() != 1 {
			ctx.Failf("gave up too early")
		}
	})
	p.at(12*time.Second+1, 1, func(ctx sim.Context, h *host) {
		if h.stack.Conns() != 0 {
			ctx.Failf("still trying")
		}
	})
	p.run()
	p.want(p.client, "opened", "failed: connection timed out")
}

func pattern(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i>>8)
	}
	return b
}

// A reader that does not read stops the writer, for as long as it wants, and the
// update that starts it again may get lost.
func TestFlowControl(t *testing.T) {
	const buffer = 10_000
	p := newPair(t, tcp.Config{Buffer: buffer}, lan())
	want := pattern(30_000)
	sent := 0
	send := func(ctx sim.Context, h *host) {
		n, err := h.stack.Write(ctx, p.conn, want[sent:])
		if err != nil {
			ctx.Failf("write: %v", err)
		}
		sent += n
	}
	p.at(time.Second, 0, func(_ sim.Context, h *host) { h.hold = true })
	p.at(time.Second, 1, func(ctx sim.Context, h *host) {
		h.on = func(ctx sim.Context, h *host, e tcp.Event) {
			if e.Kind == tcp.Writable {
				send(ctx, h)
			}
		}
		send(ctx, h)
	})
	p.at(2*time.Minute, 0, func(ctx sim.Context, h *host) {
		if got := len(h.data[p.accepted]); got != buffer || sent <= buffer*3/2 || sent > 2*buffer {
			ctx.Failf("%d bytes have arrived and %d were taken, with buffers of %d", got, sent, buffer)
		}
		h.hold = false
		if err := h.stack.Consumed(ctx, p.accepted, buffer+1); !errors.Is(err, tcp.ErrClosed) {
			ctx.Failf("consumed more than there is: %v", err)
		}
		if err := h.stack.Consumed(ctx, p.accepted, buffer); err != nil {
			ctx.Failf("%v", err)
		}
	})
	p.block(2*time.Minute-time.Millisecond/2, 2*time.Minute+time.Millisecond/2) // loses the update
	p.At(2*time.Minute+10*time.Second, "stop", p.Stop)
	p.run()
	if got := p.server.data[p.accepted]; !bytes.Equal(got, want) {
		t.Errorf("%d of %d bytes arrived, or they are wrong", len(got), len(want))
	}
}

func TestCloseWithUnreadDataResets(t *testing.T) {
	p := newPair(t, tcp.Config{}, lan())
	p.at(time.Second/2, 0, func(_ sim.Context, h *host) { h.hold = true })
	p.write(time.Second, 1, "never read")
	p.at(2*time.Second, 0, func(ctx sim.Context, h *host) {
		if err := h.stack.Close(ctx, p.accepted); err != nil {
			ctx.Failf("%v", err)
		}
		if err := h.stack.Close(ctx, p.accepted); !errors.Is(err, tcp.ErrClosed) {
			ctx.Failf("a second Close gave %v", err)
		}
	})
	if res := p.run(); res.Reason != sim.StopIdle {
		t.Error(res.Reason)
	}
	p.want(p.client, "opened", "failed: connection reset by peer")
}

func TestDataAfterCloseResets(t *testing.T) {
	p := newPair(t, tcp.Config{}, lan())
	p.at(time.Second, 0, func(ctx sim.Context, h *host) { _ = h.stack.Close(ctx, p.accepted) })
	p.write(2*time.Second, 1, "too late")
	if res := p.run(); res.Reason != sim.StopIdle {
		t.Error(res.Reason)
	}
	p.want(p.client, "opened", "ended", "failed: connection reset by peer")
}

// The other side never closes, so the closed side gives up in the end.
func TestAnOrphanEnds(t *testing.T) {
	p := newPair(t, tcp.Config{}, lan())
	p.at(time.Second, 1, func(ctx sim.Context, h *host) { _ = h.stack.Close(ctx, p.conn) })
	if res := p.run(); res.Reason != sim.StopIdle || res.Time > time.Minute {
		t.Errorf("%v at %v", res.Reason, res.Time)
	}
	p.want(p.server, "accepted", "ended", "failed: connection reset by peer")
}

func TestPorts(t *testing.T) {
	p := newPair(t, tcp.Config{}, lan())
	p.at(time.Second, 0, func(ctx sim.Context, h *host) {
		if _, _, err := h.stack.Listen(port); !errors.Is(err, tcp.ErrPortInUse) {
			ctx.Failf("listening twice gave %v", err)
		}
		l, free, err := h.stack.Listen(0)
		if err != nil || free < 49152 {
			ctx.Failf("port %d, %v", free, err)
		}
		if _, other, _ := h.stack.Listen(0); other == free {
			ctx.Failf("port %d was given out twice", free)
		}
		if err := h.stack.Unlisten(l); err != nil {
			ctx.Failf("%v", err)
		}
		if err := h.stack.Unlisten(l); !errors.Is(err, tcp.ErrClosed) {
			ctx.Failf("%v", err)
		}
		if _, _, err := h.stack.Listen(free); err != nil {
			ctx.Failf("the port is not free again: %v", err)
		}
		for range 1<<16 - 49152 - 2 {
			if _, _, err := h.stack.Listen(0); err != nil {
				ctx.Failf("%v", err)
				break
			}
		}
		if _, _, err := h.stack.Listen(0); !errors.Is(err, tcp.ErrPortInUse) {
			ctx.Failf("no port is free, but Listen gave %v", err)
		}
		if _, _, err := h.stack.Dial(ctx, 1, 1); !errors.Is(err, tcp.ErrPortInUse) {
			ctx.Failf("no port is free, but Dial gave %v", err)
		}
	})
	p.At(2*time.Second, "stop", p.Stop)
	p.run()
}

// Both ends are on the same node, with the same peer and the same numbers.
func TestANodeTalksToItself(t *testing.T) {
	p := newPair(t, tcp.Config{}, lan())
	var got []byte
	var at time.Duration
	p.at(time.Second, 0, func(ctx sim.Context, h *host) {
		h.on = func(ctx sim.Context, h *host, e tcp.Event) {
			switch e.Kind {
			case tcp.Accepted:
				if e.Peer != 0 {
					ctx.Failf("peer %v", e.Peer)
				}
			case tcp.Opened:
				_, _ = h.stack.Write(ctx, e.Conn, []byte("to myself"))
			case tcp.Received:
				got = append(got, e.Data...)
				at = ctx.Now()
			}
		}
		dial(ctx, h)
	})
	p.At(2*time.Second, "stop", p.Stop)
	p.run()
	if want := time.Second + 3*20*time.Microsecond; string(got) != "to myself" || at != want {
		t.Errorf("got %q at %v, want it at %v", got, at, want)
	}
}

// send puts a segment on the wire that no stack has sent.
func (p *pair) send(at time.Duration, from, to sim.NodeID, seg tcp.Segment) {
	p.Invoke(at, from, "forge", func(ctx sim.Context, _ sim.Node) { ctx.Send(to, seg) })
}

// A copy of the first packet arrives after the connection is over. The server
// takes it for a new connection, but must not show it to anybody.
func TestALateSynIsNoConnection(t *testing.T) {
	p := newPair(t, tcp.Config{}, lan())
	p.at(time.Second, 1, func(ctx sim.Context, h *host) { h.stack.Shutdown(ctx) })
	p.at(time.Second+10*time.Millisecond, 0, func(ctx sim.Context, h *host) { h.stack.Shutdown(ctx); listen(ctx, h) })
	p.send(time.Minute, 1, 0, tcp.Segment{Kind: tcp.Syn, Dialer: 12345, From: 50_000, To: port, Window: 1000})
	if res := p.run(); res.Reason != sim.StopIdle || p.server.stack.Conns() != 0 {
		t.Errorf("%v, %d connections", res.Reason, p.server.stack.Conns())
	}
	p.want(p.server, "accepted", "ended")
	if n := p.client.stack.Stats().Resets; n != 1 {
		t.Errorf("the client sent %d resets", n)
	}
}

func TestConfigIsChecked(t *testing.T) {
	for _, cfg := range []tcp.Config{
		{SegmentSize: -1}, {Buffer: -1}, {Retransmit: -1}, {MaxRetransmit: -1}, {Timeout: -1}, {KeepAlive: -1}, {Linger: -1}, {Loopback: -1},
	} {
		if _, err := tcp.New(cfg); err == nil {
			t.Errorf("%+v was accepted", cfg)
		}
	}
}

func TestForeignMessagesAndTimers(t *testing.T) {
	s, err := tcp.New(tcp.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Receive(nil, 0, "text"); ok {
		t.Error("took a string for a segment")
	}
	if _, ok := s.Timer(nil, 7); ok {
		t.Error("took a timer that it has not set")
	}
}

// talker sends a stream in random pieces and checks what it gets against the stream
// that the other side sends. Both streams are known in advance.
type talker struct {
	t       *testing.T
	host    *host
	out, in []byte
	sent    int
	got     int
	conn    tcp.Handle
	ended   bool
	failed  error
	closed  bool
}

func (k *talker) write(ctx sim.Context) {
	for k.conn != 0 && k.failed == nil && k.sent < len(k.out) {
		n := min(ctx.Rand().IntRange(1, 5000), len(k.out)-k.sent)
		taken, err := k.host.stack.Write(ctx, k.conn, k.out[k.sent:k.sent+n])
		if err != nil {
			ctx.Failf("write: %v", err)
			return
		}
		k.sent += taken
		if taken < n {
			return // until it is writable
		}
	}
	if k.conn != 0 && k.failed == nil && !k.closed {
		k.closed = true
		if err := k.host.stack.CloseWrite(ctx, k.conn); err != nil {
			ctx.Failf("close: %v", err)
		}
	}
}

func (k *talker) on(ctx sim.Context, _ *host, e tcp.Event) {
	if (e.Kind == tcp.Opened || e.Kind == tcp.Accepted) && k.conn == 0 {
		k.conn = e.Conn
		k.write(ctx)
		return
	}
	if e.Conn != k.conn && (e.Kind != tcp.Failed || k.conn != 0) { // dialing can fail
		ctx.Failf("an event for connection %d, not %d", e.Conn, k.conn)
		return
	}
	switch e.Kind {
	case tcp.Received:
		if k.ended || k.got+len(e.Data) > len(k.in) || !bytes.Equal(e.Data, k.in[k.got:k.got+len(e.Data)]) {
			ctx.Failf("wrong data at %d", k.got)
		}
		k.got += len(e.Data)
	case tcp.Ended:
		k.ended = true
		if k.got != len(k.in) {
			ctx.Failf("the stream ended after %d of %d bytes", k.got, len(k.in))
		}
	case tcp.Writable:
		k.write(ctx)
	case tcp.Failed:
		k.failed = e.Err
	}
}

// Two streams at once over a very bad network, with partitions and pauses. What arrives is
// always the beginning of what was sent, and if the connection survives it is all of it.
func TestStreamsSurviveABadNetwork(t *testing.T) {
	seeds := uint64(1500)
	if testing.Short() {
		seeds = 100
	}
	var broken, resent int
	for seed := range seeds {
		run := func(sink trace.Sink) (sim.Result, *talker, *talker) {
			network, err := net.New(net.Config{Default: net.Hostile()})
			if err != nil {
				t.Fatal(err)
			}
			s, err := sim.New(sim.Config{Seed: seed, Network: network, MaxTime: 5 * time.Minute, Trace: sink})
			if err != nil {
				t.Fatal(err)
			}
			r := s.Rand("streams")
			streams := [2][]byte{make([]byte, r.Intn(100_000)), make([]byte, r.Intn(20_000))}
			for _, b := range streams {
				_, _ = r.Read(b)
			}
			cfg := tcp.Config{Buffer: r.IntRange(1, 40_000), SegmentSize: r.IntRange(200, 5000), Timeout: 20 * time.Second}
			cfg.Buffer = max(cfg.Buffer, 3000)
			var ends [2]*talker
			for i := range ends {
				boot := listen
				if i == 1 {
					boot = dial
				}
				k := &talker{t: t, out: streams[i], in: streams[1-i]}
				k.host = &host{cfg: cfg, boot: boot, on: k.on}
				ends[i] = k
				s.AddNode(fmt.Sprint("end", i), func(sim.NodeID) sim.Node { return k.host })
			}
			_, err = fault.Unleash(s, fault.Profile{End: 30 * time.Second, Kinds: []fault.Kind{
				fault.Partition, fault.OneWay, fault.Loss, fault.SlowLinks, fault.Pause, fault.RarePaths, fault.Duplication, fault.Reordering,
			}})
			if err != nil {
				t.Fatal(err)
			}
			s.At(4*time.Minute, "close", func() {
				for id := range sim.NodeID(2) {
					s.Invoke(s.Now(), id, "close", func(ctx sim.Context, n sim.Node) { n.(*host).stack.Shutdown(ctx) })
				}
			})
			return s.Run(), ends[0], ends[1]
		}
		res, a, b := run(nil)
		if res.Failure != nil {
			t.Fatalf("seed %d: %v", seed, res.Failure)
		}
		if a.failed != nil || b.failed != nil {
			broken++
		} else if !a.ended || !b.ended {
			t.Errorf("seed %d: got %d of %d and %d of %d bytes", seed, a.got, len(a.in), b.got, len(b.in))
		}
		if a.host.stack.Conns()+b.host.stack.Conns() > 0 || res.Reason != sim.StopIdle {
			t.Errorf("seed %d: connections are left: %d and %d, %v", seed, a.host.stack.Conns(), b.host.stack.Conns(), res.Reason)
		}
		resent += int(a.host.stack.Stats().Resent + b.host.stack.Stats().Resent)
		if seed < 20 {
			if again, _, _ := run(nil); again.Hash != res.Hash {
				t.Errorf("seed %d: not deterministic", seed)
			}
		}
	}
	t.Logf("%d of %d connections broke, %d segments were sent again", broken, seeds, resent)
	if broken == 0 || broken > int(seeds)/3 || resent < int(seeds) {
		t.Errorf("%d of %d connections broke, %d segments were sent again", broken, seeds, resent)
	}
}
