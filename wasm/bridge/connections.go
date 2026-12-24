package bridge

import (
	"errors"
	"slices"

	"github.com/mananbatraa/deterministic-sim-tester/internal/wire"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/tcp"
	"github.com/mananbatraa/deterministic-sim-tester/wasm"
)

var errRequest = errors.New("bridge: malformed request")

// Connections returns an extension that gives the programs of a node connections. Nodes that
// are not programs can take part with a [tcp.Stack] of their own. The program finds other nodes of s
// by name, or by number as "n0"; "localhost" is the node itself.
//
// When a program ends, its connections are closed as an operating system would do it. When
// its node crashes, nobody is told.
func Connections(s *sim.Sim, cfg tcp.Config) (func() wasm.Extension, error) {
	if _, err := tcp.New(cfg); err != nil {
		return nil, err
	}
	return func() wasm.Extension {
		stack, err := tcp.New(cfg)
		if err != nil {
			panic(err) // it was fine a moment ago
		}
		return &connections{s: s, stack: stack}
	}, nil
}

type connections struct {
	s     *sim.Sim
	stack *tcp.Stack
}

// Calls implements wasm.Extension.
func (c *connections) Calls() map[string]wasm.Call {
	return map[string]wasm.Call{
		wire.Hostname: func(ctx sim.Context, _ *wasm.Guest, _ []byte) ([]byte, error) {
			return []byte(c.s.Name(ctx.ID())), nil
		},
		wire.Listen: call(1, func(_ sim.Context, v []uint32, _ []byte) ([]uint32, error) {
			h, port, err := c.stack.Listen(uint16(v[0]))
			return []uint32{uint32(h), uint32(port)}, err
		}),
		wire.Unlisten: call(1, func(_ sim.Context, v []uint32, _ []byte) ([]uint32, error) {
			return nil, c.stack.Unlisten(tcp.Handle(v[0]))
		}),
		wire.Dial: call(1, func(ctx sim.Context, v []uint32, host []byte) ([]uint32, error) {
			to, err := c.lookup(ctx, string(host))
			if err != nil {
				return nil, err
			}
			h, port, err := c.stack.Dial(ctx, to, uint16(v[0]))
			return []uint32{uint32(h), uint32(port)}, err
		}),
		wire.Write: call(1, func(ctx sim.Context, v []uint32, data []byte) ([]uint32, error) {
			n, err := c.stack.Write(ctx, tcp.Handle(v[0]), data)
			return []uint32{uint32(n)}, err
		}),
		wire.Consumed: call(2, func(ctx sim.Context, v []uint32, _ []byte) ([]uint32, error) {
			return nil, c.stack.Consumed(ctx, tcp.Handle(v[0]), int(v[1]))
		}),
		wire.CloseWrite: call(1, func(ctx sim.Context, v []uint32, _ []byte) ([]uint32, error) {
			return nil, c.stack.CloseWrite(ctx, tcp.Handle(v[0]))
		}),
		wire.Close: call(1, func(ctx sim.Context, v []uint32, _ []byte) ([]uint32, error) {
			return nil, c.stack.Close(ctx, tcp.Handle(v[0]))
		}),
	}
}

// call wraps a function that takes n numbers and data.
func call(n int, fn func(ctx sim.Context, v []uint32, data []byte) ([]uint32, error)) wasm.Call {
	return func(ctx sim.Context, _ *wasm.Guest, req []byte) ([]byte, error) {
		values, data, ok := wire.Cut(req, n)
		if !ok {
			return nil, errRequest
		}
		result, err := fn(ctx, values, data)
		if err != nil {
			return wire.Numbers(nil, code(err)), nil
		}
		return wire.Numbers(wire.Numbers(nil, 0), result...), nil
	}
}

var errNoHost = errors.New("no such host")

// code returns the number that WASI has for an error.
func code(err error) uint32 {
	switch {
	case errors.Is(err, tcp.ErrRefused):
		return wire.ConnRefused
	case errors.Is(err, tcp.ErrReset):
		return wire.ConnReset
	case errors.Is(err, tcp.ErrTimeout):
		return wire.ConnTimedOut
	case errors.Is(err, tcp.ErrPortInUse):
		return wire.AddrInUse
	case errors.Is(err, errNoHost):
		return wire.NoSuchHost
	}
	return wire.BadHandle
}

func (c *connections) lookup(ctx sim.Context, host string) (sim.NodeID, error) {
	switch host {
	case "", "localhost", "127.0.0.1", "::1":
		return ctx.ID(), nil
	}
	nodes := c.s.Nodes()
	if i := slices.IndexFunc(nodes, func(id sim.NodeID) bool { return c.s.Name(id) == host }); i >= 0 {
		return nodes[i], nil
	}
	if i := slices.IndexFunc(nodes, func(id sim.NodeID) bool { return id.String() == host }); i >= 0 {
		return nodes[i], nil
	}
	return 0, errNoHost
}

// Receive implements wasm.Extension.
func (c *connections) Receive(ctx sim.Context, g *wasm.Guest, from sim.NodeID, msg sim.Message) bool {
	events, ok := c.stack.Receive(ctx, from, msg)
	c.post(ctx, g, events)
	return ok
}

// Timer implements wasm.Extension.
func (c *connections) Timer(ctx sim.Context, g *wasm.Guest, id sim.TimerID) bool {
	events, ok := c.stack.Timer(ctx, id)
	c.post(ctx, g, events)
	return ok
}

// Exited implements wasm.Extension.
func (c *connections) Exited(ctx sim.Context) { c.stack.Shutdown(ctx) }

var frames = map[tcp.EventKind]byte{
	tcp.Opened: wire.Opened, tcp.Accepted: wire.Accepted, tcp.Received: wire.Received,
	tcp.Ended: wire.Ended, tcp.Writable: wire.Writable, tcp.Failed: wire.Failed,
}

// post tells the program what has happened. The stack is done with it, because the program
// runs at once and calls the stack again.
func (c *connections) post(ctx sim.Context, g *wasm.Guest, events []tcp.Event) {
	list := make([][]byte, len(events))
	for i, e := range events {
		f := wire.Numbers([]byte{frames[e.Kind]}, uint32(e.Conn))
		switch e.Kind {
		case tcp.Accepted:
			f = wire.Numbers(f, uint32(e.Listener), uint32(e.Port))
			f = append(f, c.s.Name(e.Peer)...)
		case tcp.Received:
			f = append(f, e.Data...)
		case tcp.Failed:
			f = wire.Numbers(f, code(e.Err))
		}
		list[i] = f
	}
	g.PostOn(ctx, wasm.Connections, list...)
}
