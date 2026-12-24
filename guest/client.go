//go:build wasip1

package guest

import (
	"encoding/binary"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/internal/wire"
)

// Turn says what a client should do with its next operation, as in package target.
type Turn uint32

// Turns.
const (
	// Go: carry it out.
	Go Turn = iota
	// Skip: leave it out and go on with the next one.
	Skip
	// Stop: do nothing more, ever.
	Stop
)

// Op is an operation of a client in the history of the run. Exactly one of its methods must be
// called, once, unless the program ends before.
type Op struct{ id uint32 }

// must stops the program: a mistake in the records would make every verdict worthless.
func must(name string, req []byte) []byte {
	answer, err := Call(name, req)
	if err != nil {
		panic(fmt.Errorf("guest: %s: %w", name, err))
	}
	return answer
}

func encode(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // strings and booleans
	}
	return b
}

// Pause sleeps for d, and until the operations of the run may begin.
func Pause(d time.Duration) {
	time.Sleep(d + time.Duration(binary.LittleEndian.Uint64(must(wire.Wait, nil))))
}

// Begin records that the client is about to ask for something, right before it does. Make all
// random choices first, so that an operation that is left out changes nothing about the next ones.
func Begin(call history.Call) (Op, Turn) {
	v, _, _ := wire.Cut(must(wire.Begin, encode(call)), 2)
	return Op{v[1]}, Turn(v[0])
}

// OK records the answer.
func (o Op) OK(reply history.Reply) { must(wire.OK, append(wire.Numbers(nil, o.id), encode(reply)...)) }

// Fail records that the operation had no effect and never will. A timeout is no proof of that.
func (o Op) Fail(note string) { must(wire.Fail, append(wire.Numbers(nil, o.id), note...)) }

// Info records that nobody knows whether the operation had or will have an effect.
func (o Op) Info(note string) { must(wire.Info, append(wire.Numbers(nil, o.id), note...)) }
