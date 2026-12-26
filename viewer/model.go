package viewer

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/lincheck"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// Model is what the page draws: a run without the events that nobody wants to
// see one by one, and with those joined that belong together. In its JSON form,
// times are nanoseconds since the start of the run.
type Model struct {
	// Title names the run.
	Title string `json:"title"`
	// Outcome is the judgement, or empty if nobody has judged the run.
	Outcome target.Outcome `json:"outcome,omitempty"`
	// Undecided says what could not be checked.
	Undecided []string `json:"undecided,omitempty"`
	// Hash identifies the execution.
	Hash string `json:"hash,omitempty"`
	// End is when the run ended.
	End time.Duration `json:"end"`
	// Heal is when all faults of the plan end, or zero if they never do.
	Heal time.Duration `json:"heal,omitempty"`
	// Nodes are the lanes. The index is the number of the node.
	Nodes []Node `json:"nodes"`
	// Messages are sorted by when they were sent.
	Messages []Message `json:"messages"`
	// Faults are sorted by when they began.
	Faults []Fault `json:"faults"`
	// Marks are all other events that are shown, in their order.
	Marks []Mark `json:"marks"`
	// Ops is what the clients did.
	Ops []Op `json:"ops"`
	// Failure is the violation, if there is one.
	Failure *Failure `json:"failure,omitempty"`
	// Counts says how many events of each kind the whole trace has.
	Counts []Count `json:"counts"`
	// Counters are the numbers that the target reports about the run.
	Counters []Count `json:"counters,omitempty"`
}

// Node is a lane of the diagram.
type Node struct {
	// Name is the name that the target gives to the node.
	Name string `json:"name"`
	// States covers the whole run without gaps.
	States []Span `json:"states"`
}

// State says whether a node can do anything.
type State string

// States of a node.
const (
	StateUp     State = "up"
	StateDown   State = "down"
	StatePaused State = "paused"
)

// Span is a time in which the state of a node does not change.
type Span struct {
	// From and To limit the span.
	From time.Duration `json:"from"`
	To   time.Duration `json:"to"`
	// State is the state in between.
	State State `json:"state"`
}

// Message is one call of Send and all that became of it.
type Message struct {
	// ID is the number of the message.
	ID uint64 `json:"id"`
	// Seq is the number of the event in which it was sent.
	Seq uint64 `json:"seq"`
	// Name is the type of the message.
	Name string `json:"name"`
	// From and To are nodes.
	From int `json:"from"`
	To   int `json:"to"`
	// Sent is when it was sent.
	Sent time.Duration `json:"sent"`
	// Digest is the hash of the content. Messages with the same digest are equal.
	Digest string `json:"digest,omitempty"`
	// Copies are the arrivals and losses. There are several if the network has
	// duplicated the message, and none if it was still under way at the end.
	Copies []Copy `json:"copies"`
}

// Copy is the fate of a message, or of one copy of it.
type Copy struct {
	// Seq is the number of the event.
	Seq uint64 `json:"seq"`
	// At is when it arrived or was lost.
	At time.Duration `json:"at"`
	// Lost says why the receiver never saw it. It is empty if it did.
	Lost string `json:"lost,omitempty"`
}

// Fault is something that went wrong for a while.
type Fault struct {
	// ID is the number of the fault.
	ID uint64 `json:"id"`
	// Name says what kind it is.
	Name string `json:"name"`
	// Detail describes it.
	Detail string `json:"detail,omitempty"`
	// From and To are when it began and ended.
	From time.Duration `json:"from"`
	To   time.Duration `json:"to"`
	// Open reports that it had not ended when the run did.
	Open bool `json:"open,omitempty"`
	// Nodes are the nodes that it hits, or whose links it hits. Empty means all.
	Nodes []int `json:"nodes,omitempty"`
}

// Mark is an event at one moment.
type Mark struct {
	// Seq is the number of the event.
	Seq uint64 `json:"seq"`
	// At is when it happened.
	At time.Duration `json:"at"`
	// Kind is the kind of the event.
	Kind trace.Kind `json:"kind"`
	// Node is where it happened, or trace.NoNode.
	Node int `json:"node"`
	// Name and Detail are those of the event.
	Name   string `json:"name,omitempty"`
	Detail string `json:"detail,omitempty"`
}

// Op is an operation of a client.
type Op struct {
	// ID is its number in the history.
	ID int `json:"id"`
	// Client is the node that asked, or trace.NoNode if the client is not a node.
	Client int `json:"client"`
	// Track tells apart what one client does at the same time, from 0.
	Track int `json:"track"`
	// Key is the object concerned.
	Key string `json:"key"`
	// Call is what was asked for, and Text also has the answer.
	Call string `json:"call"`
	Text string `json:"text"`
	// Outcome is what is known about the effect.
	Outcome history.Outcome `json:"outcome"`
	// From and To are when the client asked and when it stopped waiting.
	From time.Duration `json:"from"`
	To   time.Duration `json:"to"`
	// Open reports that the client was still waiting at the end.
	Open bool `json:"open,omitempty"`
}

// Failure is the violation that a run has shown.
type Failure struct {
	// Oracle is the check that found it.
	Oracle string `json:"oracle"`
	// At is when it showed.
	At time.Duration `json:"at"`
	// Seq is the number of the event, or zero if no event stands for it.
	Seq uint64 `json:"seq,omitempty"`
	// Node is the node concerned, or trace.NoNode.
	Node int `json:"node"`
	// Message explains it in one line, and Detail at length.
	Message string `json:"message"`
	Detail  string `json:"detail,omitempty"`
	// Order is set if the history of the clients is not linearizable.
	Order *Order `json:"order,omitempty"`
}

// Order is a lincheck.Counterexample by the numbers of its operations.
type Order struct {
	// Key is the key concerned.
	Key string `json:"key"`
	// Culprit is the operation whose answer cannot be explained.
	Culprit int `json:"culprit"`
	// Done is the longest order that is possible.
	Done []int `json:"done"`
	// State is the content of the object after that.
	State string `json:"state"`
	// Stuck are the operations of which none can be next.
	Stuck []int `json:"stuck"`
}

// Count is a number with a name.
type Count struct {
	// Name says what was counted.
	Name string `json:"name"`
	// Value is the number.
	Value int `json:"value"`
}

// maxNodes keeps a trace with a mistake from filling the memory.
const maxNodes = 10_000

// Builder is a [trace.Sink] that makes a [Model] out of a trace while the run
// goes on, so that the events that are not shown need no memory. The zero value
// is ready.
type Builder struct {
	// Timers includes timers that fire. Programs on the wasm engine have thousands.
	Timers bool

	m        Model
	counts   map[trace.Kind]int
	messages map[uint64]int // index by ID
	faults   map[uint64]int // index of those that have not ended
	last     trace.Event
	err      error
}

// Emit takes the next event. A sink cannot return an error, so [Builder.Finish]
// does.
func (b *Builder) Emit(e trace.Event) {
	if b.err != nil {
		return
	}
	if b.counts == nil {
		b.counts = map[trace.Kind]int{}
		b.messages, b.faults = map[uint64]int{}, map[uint64]int{}
	}
	if err := b.add(e); err != nil {
		b.err = fmt.Errorf("viewer: event %d (%v): %w", e.Seq, e.Kind, err)
	}
	b.last = e
}

func (b *Builder) add(e trace.Event) error {
	switch {
	case e.At < b.last.At:
		return fmt.Errorf("time goes back from %v to %v", b.last.At, e.At)
	case e.Seq <= b.last.Seq:
		return fmt.Errorf("it follows event %d", b.last.Seq)
	}
	for _, id := range []int{e.Node, e.Peer} {
		if id < trace.NoNode || id >= maxNodes {
			return fmt.Errorf("node %d is out of range", id)
		}
		for id >= len(b.m.Nodes) {
			b.m.Nodes = append(b.m.Nodes, Node{
				Name:   fmt.Sprintf("n%d", len(b.m.Nodes)),
				States: []Span{{State: StateDown}},
			})
		}
	}
	b.counts[e.Kind]++

	switch e.Kind {
	case trace.KindSend:
		if e.Node == trace.NoNode || e.Peer == trace.NoNode {
			return errors.New("a message needs a sender and a receiver")
		}
		if _, ok := b.messages[e.Ref]; ok {
			return fmt.Errorf("message %d was sent before", e.Ref)
		}
		b.messages[e.Ref] = len(b.m.Messages)
		b.m.Messages = append(b.m.Messages, Message{
			ID: e.Ref, Seq: e.Seq, Name: e.Name, From: e.Node, To: e.Peer, Sent: e.At,
			Digest: digest(e.Digest), Copies: []Copy{},
		})
		return nil
	case trace.KindDeliver:
		return b.arrive(e, "")
	case trace.KindDrop:
		if e.Peer != trace.NoNode { // else it is a call of the harness
			return b.arrive(e, e.Detail)
		}
	case trace.KindFaultStart:
		if _, ok := b.faults[e.Ref]; ok {
			return fmt.Errorf("fault %d has not ended", e.Ref)
		}
		b.faults[e.Ref] = len(b.m.Faults)
		b.m.Faults = append(b.m.Faults, Fault{
			ID: e.Ref, Name: e.Name, Detail: e.Detail, From: e.At, Nodes: nodesIn(e.Detail), Open: true,
		})
		return nil
	case trace.KindFaultEnd:
		i, ok := b.faults[e.Ref]
		if !ok {
			return fmt.Errorf("fault %d is not in force", e.Ref)
		}
		delete(b.faults, e.Ref)
		b.m.Faults[i].To, b.m.Faults[i].Open = e.At, false
		return nil
	case trace.KindTimerSet, trace.KindTimerCancel, trace.KindGuest:
		return nil
	case trace.KindTimerFire:
		if !b.Timers {
			return nil
		}
	case trace.KindBoot, trace.KindCrash, trace.KindPause, trace.KindResume:
		if e.Node == trace.NoNode {
			return errors.New("it names no node")
		}
		b.change(e)
	case trace.KindFailure:
		b.m.Failure = &Failure{Oracle: e.Name, At: e.At, Seq: e.Seq, Node: e.Node, Message: e.Detail}
	}
	b.m.Marks = append(b.m.Marks, Mark{Seq: e.Seq, At: e.At, Kind: e.Kind, Node: e.Node, Name: e.Name, Detail: e.Detail})
	return nil
}

// arrive adds the fate of a message.
func (b *Builder) arrive(e trace.Event, lost string) error {
	i, ok := b.messages[e.Ref]
	if !ok {
		return fmt.Errorf("message %d was never sent", e.Ref)
	}
	m := &b.m.Messages[i]
	if m.To != e.Node || m.From != e.Peer {
		return fmt.Errorf("message %d went from n%d to n%d", e.Ref, m.From, m.To)
	}
	if e.Kind == trace.KindDrop && lost == "" {
		lost = "lost"
	}
	m.Copies = append(m.Copies, Copy{Seq: e.Seq, At: e.At, Lost: lost})
	return nil
}

// change begins a new state of a node.
func (b *Builder) change(e trace.Event) {
	n := &b.m.Nodes[e.Node]
	state := StateUp
	switch e.Kind {
	case trace.KindBoot:
		if e.Name != "" {
			n.Name = e.Name
		}
	case trace.KindCrash:
		state = StateDown
	case trace.KindPause:
		state = StatePaused
	}
	open := &n.States[len(n.States)-1]
	if open.State == state {
		return
	}
	open.To = e.At
	if open.From == e.At { // it did not last
		open.State = state
		if k := len(n.States); k > 1 && n.States[k-2].State == state {
			n.States = n.States[:k-1]
		}
		return
	}
	n.States = append(n.States, Span{From: e.At, State: state})
}

// Finish returns the model. rep is the report about the same run. Without one,
// the model has only what is in the trace. The Builder must not be used again.
func (b *Builder) Finish(rep *target.Report) (*Model, error) {
	if b.err != nil {
		return nil, b.err
	}
	m := &b.m
	m.End = b.last.At
	if rep != nil {
		if err := m.addReport(rep); err != nil {
			return nil, err
		}
	}
	for i := range m.Nodes {
		s := m.Nodes[i].States
		s[len(s)-1].To = m.End
	}
	for _, i := range b.faults {
		m.Faults[i].To = m.End
	}
	for i := range m.Faults {
		f := &m.Faults[i]
		f.Nodes = slices.DeleteFunc(f.Nodes, func(id int) bool { return id >= len(m.Nodes) })
	}
	// JSON has null for a nil slice, which a page would have to expect everywhere.
	m.Nodes, m.Messages, m.Faults = notNil(m.Nodes), notNil(m.Messages), notNil(m.Faults)
	m.Marks, m.Ops, m.Counts = notNil(m.Marks), notNil(m.Ops), notNil(m.Counts)
	for kind, n := range b.counts {
		m.Counts = append(m.Counts, Count{kind.String(), n})
	}
	slices.SortFunc(m.Counts, func(a, b Count) int { return strings.Compare(a.Name, b.Name) })
	return m, nil
}

func notNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (m *Model) addReport(rep *target.Report) error {
	m.Title = rep.Target
	if rep.Spec.Bug != "" {
		m.Title += " with bug " + rep.Spec.Bug
	}
	m.Title += ", seed " + strconv.FormatUint(rep.Spec.Seed, 10)
	m.Outcome, m.Undecided = rep.Outcome, rep.Undecided
	m.Hash = rep.Result.Hash.String()
	m.End = max(m.End, rep.Result.Time)
	if rep.Spec.Plan != nil {
		m.Heal = rep.Spec.Plan.Heal
	}
	for _, c := range rep.Counters {
		m.Counters = append(m.Counters, Count{c.Name, c.Value})
	}
	if f := rep.Failure; f != nil {
		seq := uint64(0)
		if m.Failure != nil && m.Failure.At == f.At {
			seq = m.Failure.Seq
		}
		m.Failure = &Failure{Oracle: f.Oracle, At: f.At, Seq: seq, Node: int(f.Node), Message: f.Msg, Detail: f.Detail}
		var c *lincheck.Counterexample
		if errors.As(f.Err, &c) {
			m.Failure.Order = &Order{
				Key: c.Key, Culprit: c.Culprit.ID, State: c.State,
				Done: append([]int{}, c.Order...), Stuck: append([]int{}, c.Stuck...),
			}
		}
	}
	return m.AddHistory(rep.History)
}

// AddHistory adds what the clients did. [Builder.Finish] does it for the
// history of a report. The history must be from the same run.
func (m *Model) AddHistory(h history.History) error {
	if err := h.Validate(); err != nil {
		return fmt.Errorf("viewer: %w", err)
	}
	m.Ops = make([]Op, 0, len(h))
	busy := map[int][]int{} // by client and track: the position at which it is free again
	for i := range h {
		o := &h[i]
		op := Op{
			ID: o.ID, Client: o.Client, Key: o.Call.Key, Call: o.Call.String(), Text: o.Describe(),
			Outcome: o.Outcome, From: o.Invoke.At, To: o.Return.At, Open: o.Pending(),
		}
		until := o.Return.Pos
		if op.Open {
			op.To, until = m.End, 2*len(h)+1
		}
		if op.From > m.End || op.To > m.End {
			return fmt.Errorf("viewer: operation %d happens after the end of the run at %v", o.ID, m.End)
		}
		tracks := busy[o.Client]
		op.Track = slices.IndexFunc(tracks, func(free int) bool { return free < o.Invoke.Pos })
		if op.Track < 0 {
			op.Track = len(tracks)
			tracks = append(tracks, 0)
		}
		tracks[op.Track] = until
		busy[o.Client] = tracks
		if op.Client < 0 || op.Client >= len(m.Nodes) {
			op.Client = trace.NoNode
		}
		m.Ops = append(m.Ops, op)
	}
	return nil
}

func digest(d uint64) string {
	if d == 0 {
		return ""
	}
	return fmt.Sprintf("%016x", d)
}

var nodeOrLink = regexp.MustCompile(`^n(\d+)(?:>n(\d+))?$`)

// nodesIn returns the nodes at the end of the description of a fault, such as
// "loss 0.3: n0>n2 n1>n2". It returns nil if the fault hits all of them.
func nodesIn(detail string) []int {
	where := detail
	if i := strings.LastIndex(detail, ": "); i >= 0 {
		where = detail[i+2:]
	}
	var nodes []int
	for _, word := range strings.Fields(where) {
		match := nodeOrLink.FindStringSubmatch(word)
		if match == nil {
			return nil
		}
		for _, text := range match[1:] {
			if id, err := strconv.Atoi(text); err == nil && !slices.Contains(nodes, id) {
				nodes = append(nodes, id)
			}
		}
	}
	slices.Sort(nodes)
	return nodes
}
