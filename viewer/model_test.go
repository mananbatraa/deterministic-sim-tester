package viewer

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets/abd"
	"github.com/mananbatraa/deterministic-sim-tester/targets/election"
	"github.com/mananbatraa/deterministic-sim-tester/targets/lease"
	"github.com/mananbatraa/deterministic-sim-tester/targets/register"
	"github.com/mananbatraa/deterministic-sim-tester/targets/wal"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

const none = trace.NoNode

// build numbers the events and makes a model of them.
func build(b *Builder, events ...trace.Event) (*Model, error) {
	for i, e := range events {
		if e.Seq == 0 {
			e.Seq = uint64(i + 1)
		}
		b.Emit(e)
	}
	return b.Finish(nil)
}

func mustBuild(t *testing.T, events ...trace.Event) *Model {
	t.Helper()
	m, err := build(&Builder{}, events...)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func boot(at time.Duration, node int, name string) trace.Event {
	return trace.Event{At: at, Kind: trace.KindBoot, Node: node, Peer: none, Name: name}
}

func on(at time.Duration, kind trace.Kind, node int) trace.Event {
	return trace.Event{At: at, Kind: kind, Node: node, Peer: none}
}

func TestStates(t *testing.T) {
	for _, tt := range []struct {
		name   string
		events []trace.Event
		want   []Span
	}{
		{"up from the start", []trace.Event{boot(0, 0, "a"), on(9, trace.KindLog, 0)}, []Span{{0, 9, StateUp}}},
		{"late", []trace.Event{boot(4, 0, "a"), on(9, trace.KindLog, 0)}, []Span{{0, 4, StateDown}, {4, 9, StateUp}}},
		{"crash", []trace.Event{boot(0, 0, "a"), on(3, trace.KindCrash, 0), boot(5, 0, "a"), on(9, trace.KindLog, 0)},
			[]Span{{0, 3, StateUp}, {3, 5, StateDown}, {5, 9, StateUp}}},
		{"crash while paused", []trace.Event{boot(0, 0, "a"), on(3, trace.KindPause, 0), on(4, trace.KindCrash, 0), on(9, trace.KindLog, 0)},
			[]Span{{0, 3, StateUp}, {3, 4, StatePaused}, {4, 9, StateDown}}},
		{"restart in one instant", []trace.Event{boot(0, 0, "a"), on(3, trace.KindCrash, 0), boot(3, 0, "a"), on(9, trace.KindLog, 0)},
			[]Span{{0, 9, StateUp}}},
		{"pause in one instant with a crash", []trace.Event{boot(0, 0, "a"), on(3, trace.KindPause, 0), on(3, trace.KindCrash, 0), on(9, trace.KindLog, 0)},
			[]Span{{0, 3, StateUp}, {3, 9, StateDown}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m := mustBuild(t, tt.events...)
			if got := m.Nodes[0].States; !reflect.DeepEqual(got, tt.want) {
				t.Errorf("states are %v, want %v", got, tt.want)
			}
			if m.Nodes[0].Name != "a" {
				t.Errorf("name is %q", m.Nodes[0].Name)
			}
		})
	}
}

func TestMessages(t *testing.T) {
	send := func(at time.Duration, id uint64) trace.Event {
		return trace.Event{At: at, Kind: trace.KindSend, Node: 0, Peer: 1, Ref: id, Name: "p.Ping", Digest: 0xab}
	}
	arrive := func(at time.Duration, id uint64, kind trace.Kind, detail string) trace.Event {
		return trace.Event{At: at, Kind: kind, Node: 1, Peer: 0, Ref: id, Name: "p.Ping", Detail: detail}
	}
	m := mustBuild(t,
		send(1, 1), send(1, 2), arrive(1, 2, trace.KindDrop, "lost at random"),
		send(2, 3), arrive(3, 1, trace.KindDeliver, ""), send(3, 4), arrive(4, 3, trace.KindDeliver, ""),
		arrive(5, 1, trace.KindDrop, "node is down"),
		arrive(6, 3, trace.KindDrop, ""),
		trace.Event{At: 7, Kind: trace.KindDrop, Node: 1, Peer: none, Name: "append", Detail: "node is down"}, // a call
	)
	msg := func(id, seq uint64, sent time.Duration, copies ...Copy) Message {
		return Message{ID: id, Seq: seq, Name: "p.Ping", From: 0, To: 1, Sent: sent, Digest: "00000000000000ab", Copies: append([]Copy{}, copies...)}
	}
	want := []Message{
		msg(1, 1, 1, Copy{5, 3, ""}, Copy{8, 5, "node is down"}),
		msg(2, 2, 1, Copy{3, 1, "lost at random"}),
		msg(3, 4, 2, Copy{7, 4, ""}, Copy{9, 6, "lost"}), // without a reason it must still count as lost
		msg(4, 6, 3),
	}
	if !reflect.DeepEqual(m.Messages, want) {
		t.Errorf("messages are\n%+v, want\n%+v", m.Messages, want)
	}
	if len(m.Marks) != 1 || m.Marks[0].Kind != trace.KindDrop || m.Marks[0].Name != "append" {
		t.Errorf("a lost call is shown as %+v", m.Marks)
	}
}

func TestFaults(t *testing.T) {
	start := func(at time.Duration, id uint64, name, detail string) trace.Event {
		return trace.Event{At: at, Kind: trace.KindFaultStart, Node: none, Peer: none, Ref: id, Name: name, Detail: detail}
	}
	m := mustBuild(t, boot(0, 0, "a"), boot(0, 1, "b"), boot(0, 2, "c"),
		start(1, 1, "crash", "n1"), start(2, 2, "loss", "loss 0.3: n2>n0 n0>n2 n9>n0"), start(3, 3, "slow", "delay 1s: all links"),
		trace.Event{At: 4, Kind: trace.KindFaultEnd, Node: none, Peer: none, Ref: 1, Name: "crash"},
		on(9, trace.KindLog, 0))
	want := []Fault{
		{ID: 1, Name: "crash", Detail: "n1", From: 1, To: 4, Nodes: []int{1}},
		{ID: 2, Name: "loss", Detail: "loss 0.3: n2>n0 n0>n2 n9>n0", From: 2, To: 9, Open: true, Nodes: []int{0, 2}},
		{ID: 3, Name: "slow", Detail: "delay 1s: all links", From: 3, To: 9, Open: true},
	}
	if !reflect.DeepEqual(m.Faults, want) {
		t.Errorf("faults are\n%+v, want\n%+v", m.Faults, want)
	}
}

func TestMarks(t *testing.T) {
	events := []trace.Event{
		boot(0, 0, "a"), on(1, trace.KindTimerSet, 0), on(2, trace.KindTimerFire, 0), on(2, trace.KindTimerCancel, 0),
		on(3, trace.KindGuest, 0), on(3, trace.KindDisk, 0), on(4, trace.KindPersist, 0), on(4, trace.KindControl, none),
		{At: 5, Kind: trace.KindFailure, Node: 0, Peer: none, Name: "panic", Detail: "oh"},
	}
	for _, timers := range []bool{false, true} {
		m, err := build(&Builder{Timers: timers}, events...)
		if err != nil {
			t.Fatal(err)
		}
		var kinds []string
		for _, k := range m.Marks {
			kinds = append(kinds, k.Kind.String())
		}
		want := "boot disk persist control failure"
		if timers {
			want = "boot timer-fire disk persist control failure"
		}
		if got := strings.Join(kinds, " "); got != want {
			t.Errorf("with timers=%v the marks are %s, want %s", timers, got, want)
		}
		total := 0
		for _, c := range m.Counts {
			total += c.Value
		}
		if total != len(events) {
			t.Errorf("%d events are counted, want %d", total, len(events))
		}
		if f := (Failure{Oracle: "panic", At: 5, Seq: 9, Node: 0, Message: "oh"}); m.Failure == nil || *m.Failure != f {
			t.Errorf("failure is %+v, want %+v", m.Failure, f)
		}
	}
}

func TestBadTraces(t *testing.T) {
	send := trace.Event{At: 1, Kind: trace.KindSend, Node: 0, Peer: 1, Ref: 7}
	for _, tt := range []struct {
		name   string
		events []trace.Event
		want   string
	}{
		{"time", []trace.Event{on(2, trace.KindLog, 0), on(1, trace.KindLog, 0)}, "time goes back"},
		{"order", []trace.Event{{Seq: 5, Kind: trace.KindLog, Peer: none}, {Seq: 5, Kind: trace.KindLog, Peer: none}}, "follows event 5"},
		{"huge node", []trace.Event{on(1, trace.KindLog, 1<<40)}, "out of range"},
		{"negative node", []trace.Event{on(1, trace.KindLog, -2)}, "out of range"},
		{"no sender", []trace.Event{{Kind: trace.KindSend, Node: none, Peer: 1}}, "needs a sender"},
		{"no receiver", []trace.Event{{Kind: trace.KindSend, Node: 1, Peer: none}}, "needs a sender"},
		{"sent twice", []trace.Event{send, send}, "was sent before"},
		{"never sent", []trace.Event{{Kind: trace.KindDeliver, Node: 1, Peer: 0, Ref: 7}}, "never sent"},
		{"wrong receiver", []trace.Event{send, {At: 1, Kind: trace.KindDeliver, Node: 0, Peer: 1, Ref: 7}}, "went from n0 to n1"},
		{"wrong sender", []trace.Event{send, {At: 1, Kind: trace.KindDeliver, Node: 1, Peer: 2, Ref: 7}}, "went from n0 to n1"},
		{"boot nowhere", []trace.Event{on(1, trace.KindBoot, none)}, "no node"},
		{"fault twice", []trace.Event{on(1, trace.KindFaultStart, none), on(1, trace.KindFaultStart, none)}, "has not ended"},
		{"fault end", []trace.Event{on(1, trace.KindFaultEnd, none)}, "not in force"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// What comes after the mistake must not hide it.
			_, err := build(&Builder{}, append(tt.events, on(3, trace.KindLog, 0))...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error is %v, want %q", err, tt.want)
			}
		})
	}
}

func TestEmptyTrace(t *testing.T) {
	data, err := json.Marshal(mustBuild(t))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "null") {
		t.Errorf("the page would have to expect null: %s", data)
	}
}

func TestHistory(t *testing.T) {
	var now time.Duration
	rec := history.NewRecorder(func() time.Duration { return now })
	do := func(at time.Duration, client int) int {
		now = at
		return rec.Invoke(client, history.Call{Do: history.Read, Key: "x"})
	}
	ok := func(at time.Duration, id int) {
		now = at
		if err := rec.OK(id, history.Reply{Value: "1", OK: true}); err != nil {
			t.Fatal(err)
		}
	}
	a := do(1, 0)
	b := do(2, 0) // at the same time as a
	ok(3, a)
	c := do(3, 0) // in the instant in which a has ended
	ok(4, b)
	ok(5, c)
	do(6, 0) // never ends
	do(7, 0)
	do(8, 1) // not a node, there is only one

	m := mustBuild(t, boot(0, 0, "a"), on(9, trace.KindLog, 0))
	if err := m.AddHistory(rec.History()); err != nil {
		t.Fatal(err)
	}
	op := func(id, client, track int, from, to time.Duration) Op {
		return Op{ID: id, Client: client, Track: track, Key: "x", Call: "read(x)", Text: `read(x) = "1"`, Outcome: history.OK, From: from, To: to}
	}
	open := func(o Op) Op {
		o.Text, o.Outcome, o.Open = "read(x) = ?", history.Info, true
		return o
	}
	want := []Op{
		op(0, 0, 0, 1, 3), op(1, 0, 1, 2, 4), op(2, 0, 0, 3, 5),
		open(op(3, 0, 0, 6, 9)), open(op(4, 0, 1, 7, 9)), open(op(5, none, 0, 8, 9)),
	}
	if !reflect.DeepEqual(m.Ops, want) {
		t.Errorf("operations are\n%+v, want\n%+v", m.Ops, want)
	}

	short := mustBuild(t, boot(0, 0, "a"), on(4, trace.KindLog, 0))
	if err := short.AddHistory(rec.History()); err == nil || !strings.Contains(err.Error(), "after the end") {
		t.Errorf("a history of another run gives %v", err)
	}
	if err := m.AddHistory(history.History{{ID: 3}}); err == nil {
		t.Error("an invalid history is accepted")
	}
}

// run executes a seed and returns its trace, its report and its model.
func run(t *testing.T, tgt target.Target, spec target.Spec) ([]trace.Event, *target.Report, *Model) {
	t.Helper()
	var rec trace.Recorder
	var b Builder
	rep, err := target.Execute(&tgt, spec, target.Options{Trace: trace.SinkFunc(func(e trace.Event) {
		rec.Emit(e)
		b.Emit(e)
	})})
	if err != nil {
		t.Fatal(err)
	}
	m, err := b.Finish(&rep)
	if err != nil {
		t.Fatalf("%s, seed %d: %v", tgt.Name, spec.Seed, err)
	}
	return rec.Events, &rep, m
}

// Real runs with all kinds of faults: nothing may be lost or invented on the way
// from the trace to the model.
func TestRealRuns(t *testing.T) {
	crashes, pauses, failures := 0, 0, 0
	for _, tgt := range []target.Target{abd.Target(), election.Target(), lease.Target(), register.Target(), wal.Target()} {
		specs := []target.Spec{}
		for seed := range uint64(15) {
			specs = append(specs, target.Spec{Seed: seed})
		}
		for _, bug := range tgt.BugNames() {
			specs = append(specs, target.Spec{Seed: 1, Bug: bug}, target.Spec{Seed: 2, Bug: bug})
		}
		for _, spec := range specs {
			events, rep, m := run(t, tgt, spec)
			audit(t, events, m)
			if m.End != rep.Result.Time {
				t.Errorf("%s: the model ends at %v and the run at %v", m.Title, m.End, rep.Result.Time)
			}
			if len(m.Nodes) != len(rep.Nodes) || len(m.Ops) != len(rep.History) || (m.Failure != nil) != (rep.Failure != nil) {
				t.Errorf("%s: %d nodes, %d operations, failure %v do not match the report", m.Title, len(m.Nodes), len(m.Ops), m.Failure)
			}
			for i, n := range m.Nodes {
				if n.Name != rep.Nodes[i] {
					t.Errorf("%s: node %d is called %q, want %q", m.Title, i, n.Name, rep.Nodes[i])
				}
				for _, s := range n.States {
					switch s.State {
					case StateDown:
						crashes++
					case StatePaused:
						pauses++
					}
				}
			}
			if m.Failure != nil {
				failures++
			}
		}
	}
	if crashes < 100 || pauses < 50 || failures < 5 {
		t.Errorf("too quiet: %d crashes, %d pauses, %d failures", crashes, pauses, failures)
	}
}

func audit(t *testing.T, events []trace.Event, m *Model) {
	t.Helper()
	arrivals := map[uint64]Copy{}
	sent := map[uint64]Message{}
	for _, msg := range m.Messages {
		sent[msg.Seq] = msg
		for _, c := range msg.Copies {
			arrivals[c.Seq] = c
		}
	}
	marks := map[uint64]Mark{}
	for _, k := range m.Marks {
		marks[k.Seq] = k
	}
	for _, n := range m.Nodes {
		if n.States[0].From != 0 || n.States[len(n.States)-1].To != m.End {
			t.Fatalf("%s: the states of %s do not cover the run: %v", m.Title, n.Name, n.States)
		}
		for i := 1; i < len(n.States); i++ {
			if a, b := n.States[i-1], n.States[i]; a.To != b.From || a.State == b.State || a.From >= a.To && i > 1 {
				t.Fatalf("%s: %s goes from %v to %v", m.Title, n.Name, a, b)
			}
		}
	}
	for _, e := range events {
		ok := true
		switch e.Kind {
		case trace.KindSend:
			msg := sent[e.Seq]
			ok = msg.ID == e.Ref && msg.From == e.Node && msg.To == e.Peer && msg.Sent == e.At
		case trace.KindDeliver:
			c, found := arrivals[e.Seq]
			ok = found && c.At == e.At && c.Lost == "" && upAt(&m.Nodes[e.Node], e.At)
		case trace.KindDrop:
			if e.Peer != none {
				c, found := arrivals[e.Seq]
				ok = found && c.At == e.At && c.Lost == e.Detail
			}
		case trace.KindLog, trace.KindDisk, trace.KindPersist, trace.KindCrash, trace.KindInvoke, trace.KindBuggify:
			k, found := marks[e.Seq]
			ok = found && k.Kind == e.Kind && k.At == e.At && k.Node == e.Node && k.Detail == e.Detail
		}
		if !ok {
			t.Fatalf("%s: the model does not have %v", m.Title, e)
		}
	}
	starts, ends := 0, 0
	for _, e := range events {
		switch e.Kind {
		case trace.KindFaultStart:
			starts++
		case trace.KindFaultEnd:
			ends++
		}
	}
	for _, f := range m.Faults {
		if f.To < f.From || f.Open && f.To != m.End {
			t.Fatalf("%s: fault %+v", m.Title, f)
		}
		if !f.Open {
			ends--
		}
	}
	if starts != len(m.Faults) || ends != 0 {
		t.Fatalf("%s: %d of %d faults, %d ends are missing", m.Title, len(m.Faults), starts, ends)
	}
}

// upAt says whether a node was up in this instant, including its limits.
func upAt(n *Node, at time.Duration) bool {
	for _, s := range n.States {
		if s.State == StateUp && s.From <= at && at <= s.To {
			return true
		}
	}
	return false
}

// A run can go on after its last event, until its time is up.
func TestQuietEnd(t *testing.T) {
	var b Builder
	b.Emit(trace.Event{Seq: 1, At: 3, Kind: trace.KindBoot, Node: 0, Peer: none, Name: "a"})
	b.Emit(trace.Event{Seq: 2, At: 4, Kind: trace.KindFaultStart, Node: none, Peer: none, Ref: 1, Name: "crash", Detail: "n0"})
	m, err := b.Finish(&target.Report{Target: "x", Result: sim.Result{Time: 20}})
	if err != nil {
		t.Fatal(err)
	}
	if s := m.Nodes[0].States; m.End != 20 || s[len(s)-1].To != 20 || m.Faults[0].To != 20 {
		t.Errorf("the model ends at %v, with states %v and faults %v", m.End, s, m.Faults)
	}
}

func TestCounterexample(t *testing.T) {
	_, rep, m := run(t, abd.Target(), target.Spec{Seed: 2, Bug: "no-write-back"})
	f := m.Failure
	if f == nil || f.Order == nil || f.Oracle != target.OracleLinearizability || f.Seq != 0 {
		t.Fatalf("failure is %+v", f)
	}
	culprit := m.Ops[f.Order.Culprit]
	if culprit.To != rep.Failure.At || culprit.Client != f.Node || culprit.Key != f.Order.Key {
		t.Errorf("the culprit is %+v, but the failure is %+v", culprit, rep.Failure)
	}
	if len(f.Order.Done) == 0 || len(f.Order.Stuck) == 0 || f.Order.State == "" {
		t.Errorf("the order is incomplete: %+v", f.Order)
	}
	if m.Title != "abd with bug no-write-back, seed 2" || m.Outcome != target.Fail || m.Hash != rep.Result.Hash.String() || m.Heal != 10*time.Second {
		t.Errorf("model is %q, %s, %s, heals at %v", m.Title, m.Outcome, m.Hash, m.Heal)
	}
}

func TestInvariantFailure(t *testing.T) {
	events, rep, m := run(t, election.Target(), target.Spec{Seed: 105, Bug: "forget-vote"})
	last := events[len(events)-1]
	if f := m.Failure; f == nil || f.Order != nil || f.Seq != last.Seq || last.Kind != trace.KindFailure || f.Oracle != rep.Failure.Oracle {
		t.Errorf("failure is %+v, and the last event %v", m.Failure, last)
	}
}
