package bridge

import (
	"encoding/binary"
	"encoding/json"
	"fmt"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/internal/wire"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/wasm"
)

// Workload returns an extension for programs that are clients. Their operations are recorded
// in rec, with the number of the node as the client, and asked of gate, which may be nil. The
// program uses guest.Begin and guest.Pause.
func Workload(rec *history.Recorder, gate *target.Gate) func() wasm.Extension {
	return func() wasm.Extension { return &workload{rec: rec, gate: gate} }
}

type workload struct {
	rec  *history.Recorder
	gate *target.Gate
}

// Calls implements wasm.Extension.
func (w *workload) Calls() map[string]wasm.Call {
	return map[string]wasm.Call{
		wire.Wait: func(sim.Context, *wasm.Guest, []byte) ([]byte, error) {
			return binary.LittleEndian.AppendUint64(nil, uint64(w.gate.Wait())), nil
		},
		wire.Begin: func(ctx sim.Context, _ *wasm.Guest, req []byte) ([]byte, error) {
			var c history.Call
			if err := json.Unmarshal(req, &c); err != nil {
				return nil, fmt.Errorf("bridge: call: %w", err)
			}
			turn, id := w.gate.Next(), 0
			if turn == target.Go {
				id = w.rec.Invoke(int(ctx.ID()), c)
			}
			return wire.Numbers(nil, uint32(turn), uint32(id)), nil
		},
		wire.OK: complete(func(id int, rest []byte) error {
			var r history.Reply
			if err := json.Unmarshal(rest, &r); err != nil {
				return fmt.Errorf("bridge: reply: %w", err)
			}
			return w.rec.OK(id, r)
		}),
		wire.Fail: complete(func(id int, note []byte) error { return w.rec.Fail(id, string(note)) }),
		wire.Info: complete(func(id int, note []byte) error { return w.rec.Info(id, string(note)) }),
	}
}

func complete(fn func(id int, rest []byte) error) wasm.Call {
	return func(_ sim.Context, _ *wasm.Guest, req []byte) ([]byte, error) {
		id, rest, ok := wire.Cut(req, 1)
		if !ok {
			return nil, errRequest
		}
		return nil, fn(int(id[0]), rest)
	}
}

// Receive implements wasm.Extension.
func (*workload) Receive(sim.Context, *wasm.Guest, sim.NodeID, sim.Message) bool { return false }

// Timer implements wasm.Extension.
func (*workload) Timer(sim.Context, *wasm.Guest, sim.TimerID) bool { return false }

// Exited implements wasm.Extension.
func (*workload) Exited(sim.Context) {}
