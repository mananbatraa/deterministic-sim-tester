package history

import (
	"errors"
	"fmt"
	"slices"
	"time"
)

// ErrNotOpen is returned when a completion names an operation that does not
// exist or is already complete.
var ErrNotOpen = errors.New("history: the operation is not open")

// Recorder writes down a history while it happens. Clients of a simulation can
// share one. The recorder is not part of the simulated world: what it knows
// survives every crash.
type Recorder struct {
	now       func() time.Duration
	ops       []Op
	pos       int
	processes int
	idle      map[int][]int // by client: processes that can take an operation
	answered  map[int]int   // by client: operations with a reply
}

// NewRecorder returns an empty recorder that takes the time from now, usually
// the Now method of a sim.Sim. Do not use the clock of a node, which may be
// wrong.
func NewRecorder(now func() time.Duration) *Recorder {
	return &Recorder{now: now, idle: map[int][]int{}, answered: map[int]int{}}
}

func (r *Recorder) moment() Moment {
	r.pos++
	return Moment{Pos: r.pos, At: r.now()}
}

// Invoke records that a client asks for something and returns the ID of the
// operation. A client may have several operations open at once; each belongs to
// a process of its own.
func (r *Recorder) Invoke(client int, call Call) int {
	var process int
	if idle := r.idle[client]; len(idle) > 0 {
		process = idle[0]
		r.idle[client] = idle[1:]
	} else {
		process = r.processes
		r.processes++
	}
	id := len(r.ops)
	r.ops = append(r.ops, Op{
		ID: id, Client: client, Process: process, Call: call,
		Outcome: Info, Invoke: r.moment(),
	})
	return id
}

// OK records the answer to an operation.
func (r *Recorder) OK(id int, reply Reply) error {
	return r.complete(id, OK, reply, "")
}

// Fail records that an operation had no effect and never will. If that is not
// certain, use [Recorder.Info].
func (r *Recorder) Fail(id int, note string) error {
	return r.complete(id, Fail, Reply{}, note)
}

// Info records that the client gave up on an operation, which may have taken
// effect or may still do so. If the answer arrives later after all, ignore it.
// Operations that are open when the history is taken have the same outcome.
func (r *Recorder) Info(id int, note string) error {
	return r.complete(id, Info, Reply{}, note)
}

func (r *Recorder) complete(id int, outcome Outcome, reply Reply, note string) error {
	if id < 0 || id >= len(r.ops) || !r.ops[id].Pending() {
		return fmt.Errorf("%w: %d cannot become %q", ErrNotOpen, id, outcome)
	}
	o := &r.ops[id]
	o.Outcome, o.Reply, o.Note, o.Return = outcome, reply, note, r.moment()
	if outcome == OK {
		r.answered[o.Client]++
	}
	if outcome != Info {
		r.idle[o.Client] = append(r.idle[o.Client], o.Process)
		slices.Sort(r.idle[o.Client])
	}
	return nil
}

// Len returns how many operations were invoked.
func (r *Recorder) Len() int { return len(r.ops) }

// Answered returns how many operations of a client have got a reply.
func (r *Recorder) Answered(client int) int { return r.answered[client] }

// Open reports whether an operation waits for its completion.
func (r *Recorder) Open(id int) bool {
	return id >= 0 && id < len(r.ops) && r.ops[id].Pending()
}

// History returns a copy of everything recorded so far.
func (r *Recorder) History() History { return slices.Clone(History(r.ops)) }
