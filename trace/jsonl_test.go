package trace

import (
	"bytes"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"
)

// everyKind has an event of each kind, with every field set in some and none in
// others.
func everyKind() []Event {
	var events []Event
	for k := KindBoot; int(k) < len(kindNames); k++ {
		e := Event{Seq: uint64(k) + 6, At: time.Duration(k) * time.Second, Kind: k, Node: NoNode, Peer: NoNode}
		if k%2 == 0 {
			e.Node, e.Peer = int(k)%4, 0
			e.Lamport, e.Ref, e.Digest = 1<<63, 1<<64-1, 1<<64-2
			e.Name, e.Detail = "a <b> & é", "line\none"
		}
		events = append(events, e)
	}
	events[1].Name, events[3].Detail = "\xff\x00", "bad \xc3 text"
	return events
}

func write(t testing.TB, events []Event) []byte {
	t.Helper()
	var b bytes.Buffer
	w := NewWriter(&b)
	for _, e := range events {
		w.Emit(e)
	}
	if err := w.Flush(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestJSONLRoundTrip(t *testing.T) {
	events := everyKind()
	data := write(t, events)
	if n := bytes.Count(data, []byte("\n")); n != len(events)+1 {
		t.Errorf("%d lines for %d events", n, len(events))
	}
	got, err := Read(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, events) {
		t.Errorf("got\n%v\nwant\n%v", got, events)
	}
	if got, err := Read(bytes.NewReader(write(t, nil))); err != nil || len(got) != 0 {
		t.Errorf("empty trace: %v, %v", got, err)
	}
}

// The form of the file is a promise to other tools.
func TestJSONLFormat(t *testing.T) {
	got := string(write(t, []Event{
		{Seq: 1, At: 1500, Kind: KindSend, Node: 0, Peer: 2, Lamport: 3, Ref: 4, Name: "main.Ping", Digest: 0xab},
		{Seq: 2, At: 2000, Kind: KindControl, Node: NoNode, Peer: NoNode, Detail: "a>b"},
	}))
	want := `{"format":"dst-trace","version":1}
{"seq":1,"at":1500,"kind":"send","node":0,"peer":2,"lamport":3,"ref":4,"name":"main.Ping","digest":"00000000000000ab"}
{"seq":2,"at":2000,"kind":"control","detail":"a>b"}
`
	if got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func TestReadErrors(t *testing.T) {
	const header = `{"format":"dst-trace","version":1}` + "\n"
	for name, tt := range map[string]struct{ text, want string }{
		"empty":         {"", "header"},
		"format":        {`{"format":"other","version":1}`, `format "other"`},
		"version":       {`{"format":"dst-trace","version":2}`, "version 2"},
		"syntax":        {header + "{", "event 1"},
		"cut off":       {header + `{"seq":1,"at":0,"kind":"boot"}` + "\n" + `{"seq":2,`, "event 2"},
		"unknown field": {header + `{"seq":1,"kind":"boot","x":1}`, "unknown field"},
		"unknown kind":  {header + `{"seq":1,"kind":"party"}`, `unknown kind "party"`},
		"empty kind":    {header + `{"seq":1,"kind":""}`, `unknown kind ""`},
		"no kind":       {header + `{"seq":1}`, "no kind"},
		"digest":        {header + `{"seq":1,"kind":"boot","digest":"xyz"}`, "digest"},
		"gap":           {header + `{"seq":1,"kind":"boot"}` + "\n" + `{"seq":3,"kind":"boot"}`, "event 2: number 3 follows 1"},
	} {
		if _, err := Read(strings.NewReader(tt.text)); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: error %v, want %q", name, err, tt.want)
		}
	}
}

func TestKindText(t *testing.T) {
	for k := KindBoot; int(k) < len(kindNames); k++ {
		text, err := k.MarshalText()
		if err != nil {
			t.Fatal(err)
		}
		var back Kind
		if err := back.UnmarshalText(text); err != nil || back != k {
			t.Errorf("%v came back as %v: %v", k, back, err)
		}
	}
	for _, k := range []Kind{0, 200} {
		if _, err := k.MarshalText(); err == nil {
			t.Errorf("kind %d has a text", k)
		}
	}
}

type brokenPipe struct{ room int }

var errPipe = errors.New("broken pipe")

func (b *brokenPipe) Write(p []byte) (int, error) {
	if b.room -= len(p); b.room < 0 {
		return 0, errPipe
	}
	return len(p), nil
}

func TestWriterKeepsTheFirstError(t *testing.T) {
	for _, room := range []int{0, 100_000} {
		w := NewWriter(&brokenPipe{room})
		for i := range 5000 {
			w.Emit(Event{Seq: uint64(i) + 1, Kind: KindLog, Detail: "a line that takes some room"})
		}
		if err := w.Flush(); !errors.Is(err, errPipe) {
			t.Errorf("room for %d bytes: error %v", room, err)
		}
	}
	w := NewWriter(&bytes.Buffer{})
	w.Emit(Event{Seq: 1})
	w.Emit(Event{Seq: 2, Kind: KindLog})
	if err := w.Flush(); err == nil || !strings.Contains(err.Error(), "unknown kind") {
		t.Errorf("an event without a kind: %v", err)
	}
}

func FuzzRead(f *testing.F) {
	f.Add(write(f, everyKind()))
	f.Add(write(f, nil))
	f.Fuzz(func(t *testing.T, data []byte) {
		events, err := Read(bytes.NewReader(data))
		if err != nil {
			return
		}
		back, err := Read(bytes.NewReader(write(t, events)))
		if err != nil || !reflect.DeepEqual(events, back) {
			t.Errorf("%v became %v: %v", events, back, err)
		}
	})
}
