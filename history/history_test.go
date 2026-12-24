package history

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// ticker returns a clock that advances by a millisecond per reading.
func ticker() func() time.Duration {
	var t time.Duration
	return func() time.Duration {
		t += time.Millisecond
		return t
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// sample has every outcome: two clients, a failure, a timeout and a pending
// operation.
func sample(t *testing.T) History {
	t.Helper()
	r := NewRecorder(ticker())
	w := r.Invoke(0, Call{Do: Write, Key: "x", Value: "1"})
	c := r.Invoke(1, Call{Do: CAS, Key: "x", Old: "1", Value: "2"})
	must(t, r.OK(w, Reply{}))
	must(t, r.Info(c, "timeout"))
	d := r.Invoke(0, Call{Do: Delete, Key: "y"})
	g := r.Invoke(1, Call{Do: Read, Key: "x"})
	must(t, r.Fail(d, "refused"))
	must(t, r.OK(g, Reply{Value: "2", OK: true}))
	r.Invoke(1, Call{Do: Read, Key: "y"})
	return r.History()
}

func TestRecorder(t *testing.T) {
	h := sample(t)
	must(t, h.Validate())
	at := func(pos int) Moment { return Moment{pos, time.Duration(pos) * time.Millisecond} }
	want := History{
		{ID: 0, Client: 0, Process: 0, Call: Call{Do: Write, Key: "x", Value: "1"}, Outcome: OK, Invoke: at(1), Return: at(3)},
		{ID: 1, Client: 1, Process: 1, Call: Call{Do: CAS, Key: "x", Old: "1", Value: "2"}, Outcome: Info, Note: "timeout", Invoke: at(2), Return: at(4)},
		{ID: 2, Client: 0, Process: 0, Call: Call{Do: Delete, Key: "y"}, Outcome: Fail, Note: "refused", Invoke: at(5), Return: at(7)},
		// The timeout ended process 1.
		{ID: 3, Client: 1, Process: 2, Call: Call{Do: Read, Key: "x"}, Outcome: OK, Reply: Reply{"2", true}, Invoke: at(6), Return: at(8)},
		{ID: 4, Client: 1, Process: 2, Call: Call{Do: Read, Key: "y"}, Outcome: Info, Invoke: at(9)},
	}
	if !reflect.DeepEqual(h, want) {
		t.Errorf("got\n%v\nwant\n%v", h, want)
	}
	if !h[0].Before(&h[2]) || h[0].Before(&h[1]) || h[1].Before(&h[4]) || !h[4].Pending() || h[1].Pending() {
		t.Error("wrong order or pending state")
	}
}

func TestAnsweredCountsRepliesByClient(t *testing.T) {
	r := NewRecorder(ticker())
	for i, end := range []func(id int) error{
		func(id int) error { return r.OK(id, Reply{}) },
		func(id int) error { return r.OK(id, Reply{OK: true}) },
		func(id int) error { return r.Fail(id, "refused") },
		func(id int) error { return r.Info(id, "timeout") },
		func(int) error { return nil },
	} {
		must(t, end(r.Invoke(7, Call{Do: Read, Key: "x"})))
		if got, want := r.Answered(7), min(i+1, 2); got != want {
			t.Errorf("after %d operations: %d answered, want %d", i+1, got, want)
		}
	}
	if n := r.Answered(8); n != 0 {
		t.Errorf("a client that did nothing has %d answers", n)
	}
}

func TestRecorderOverlappingCallsOfOneClient(t *testing.T) {
	r := NewRecorder(ticker())
	a := r.Invoke(7, Call{Do: Read})
	b := r.Invoke(7, Call{Do: Read})
	must(t, r.OK(b, Reply{}))
	must(t, r.OK(a, Reply{}))
	r.Invoke(7, Call{Do: Read})
	r.Invoke(7, Call{Do: Read})
	r.Invoke(7, Call{Do: Read})
	h := r.History()
	must(t, h.Validate())
	var got []int
	for _, o := range h {
		got = append(got, o.Process)
	}
	if !reflect.DeepEqual(got, []int{0, 1, 0, 1, 2}) {
		t.Errorf("processes %v", got)
	}
}

func TestRecorderRefusesSecondCompletion(t *testing.T) {
	r := NewRecorder(ticker())
	id := r.Invoke(0, Call{Do: Read})
	if !r.Open(id) || r.Open(-1) || r.Open(1) {
		t.Error("Open is wrong")
	}
	must(t, r.Info(id, "timeout"))
	before := r.History()
	for _, err := range []error{
		r.OK(id, Reply{}), r.Fail(id, ""), r.Info(id, ""), r.OK(-1, Reply{}), r.OK(1, Reply{}),
	} {
		if !errors.Is(err, ErrNotOpen) {
			t.Errorf("error %v", err)
		}
	}
	if r.Open(id) || r.Len() != 1 || !reflect.DeepEqual(before, r.History()) {
		t.Error("a refused completion changed something")
	}
}

func TestHistoryIsACopy(t *testing.T) {
	r := NewRecorder(ticker())
	id := r.Invoke(0, Call{Do: Read})
	h := r.History()
	must(t, r.OK(id, Reply{}))
	if !h[0].Pending() {
		t.Error("the history changed after it was taken")
	}
}

func TestValidate(t *testing.T) {
	tests := []struct {
		name   string
		change func(h History) History
		want   string
	}{
		{"id", func(h History) History { h[1].ID = 5; return h }, "its ID is 5"},
		{"no action", func(h History) History { h[0].Call.Do = ""; return h }, "no action"},
		{"outcome", func(h History) History { h[0].Outcome = "maybe"; return h }, `unknown outcome "maybe"`},
		{"ok without return", func(h History) History { h[0].Return = Moment{}; return h }, "never returned"},
		{"time without position", func(h History) History { h[4].Return.At = 1; return h }, "no position"},
		{"return first", func(h History) History { h[1].Return.Pos = 1; return h }, "returned before it was invoked"},
		{"reply of a failure", func(h History) History { h[2].Reply.OK = true; return h }, "has a reply"},
		{"negative time", func(h History) History { h[0].Invoke.At = -1; return h }, "negative time"},
		{"not UTF-8", func(h History) History { h[0].Call.Key = "\xff"; return h }, "UTF-8"},
		{"not sorted", func(h History) History { h[1].Invoke.Pos, h[0].Invoke.Pos = 1, 2; return h }, "invoked before"},
		{"position taken", func(h History) History { h[0].Return.Pos = 4; return h }, "position 4 is taken"},
		{"position too large", func(h History) History { h[4].Invoke.Pos = 10; return h }, "not between 1 and 9"},
		{"position zero", func(h History) History { h[0].Invoke.Pos = 0; return h }, "not between 1 and 9"},
		{"gap", func(h History) History { return h[:3] }, "not between"},
		{"process of another client", func(h History) History { h[2].Client = 1; return h }, "belongs to client 0"},
		{"process after unknown", func(h History) History { h[3].Process = 1; return h }, "whose outcome is unknown"},
		{"busy process", func(h History) History { h[1].Process, h[1].Client = 0, 0; return h }, "still busy"},
		{"time goes back", func(h History) History { h[3].Return.At = 1; return h }, "time goes back"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := tt.change(sample(t))
			err := h.Validate()
			if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %v, want %q", err, tt.want)
			}
			if _, err := json.Marshal(h); !errors.Is(err, ErrInvalid) {
				t.Errorf("Marshal: %v", err)
			}
		})
	}
	must(t, History(nil).Validate())
}

func TestJSON(t *testing.T) {
	h := sample(t)
	data, err := json.Marshal(h)
	must(t, err)
	want := `[{"id":0,"client":0,"process":0,"do":"write","key":"x","value":"1","outcome":"ok","invoke":{"pos":1,"at":"1ms"},"return":{"pos":3,"at":"3ms"}},` +
		`{"id":1,"client":1,"process":1,"do":"cas","key":"x","old":"1","value":"2","outcome":"info","note":"timeout","invoke":{"pos":2,"at":"2ms"},"return":{"pos":4,"at":"4ms"}},` +
		`{"id":2,"client":0,"process":0,"do":"delete","key":"y","outcome":"fail","note":"refused","invoke":{"pos":5,"at":"5ms"},"return":{"pos":7,"at":"7ms"}},` +
		`{"id":3,"client":1,"process":2,"do":"read","key":"x","outcome":"ok","reply":{"value":"2","ok":true},"invoke":{"pos":6,"at":"6ms"},"return":{"pos":8,"at":"8ms"}},` +
		`{"id":4,"client":1,"process":2,"do":"read","key":"y","outcome":"info","invoke":{"pos":9,"at":"9ms"}}]`
	if string(data) != want {
		t.Errorf("got  %s\nwant %s", data, want)
	}
	var back History
	must(t, json.Unmarshal(data, &back))
	if !reflect.DeepEqual(h, back) {
		t.Errorf("read back\n%v", back)
	}
}

func TestJSONErrors(t *testing.T) {
	op := `{"id":0,"client":0,"process":0,"do":"read","outcome":"ok","invoke":{"pos":1,"at":"1ms"},"return":{"pos":2,"at":"2ms"}}`
	var h History
	must(t, json.Unmarshal([]byte("["+op+"]"), &h))
	for name, text := range map[string]string{
		"syntax":             `[`,
		"unknown field":      strings.Replace("["+op+"]", `"do"`, `"dont":1,"do"`, 1),
		"duration":           strings.Replace("["+op+"]", `"1ms"`, `"1 parsec"`, 1),
		"invalid":            strings.Replace("["+op+"]", `"id":0`, `"id":1`, 1),
		"return without pos": strings.Replace("["+op+"]", `"pos":2`, `"pos":0`, 1),
		"two histories":      "[" + op + "][]",
	} {
		kept := h
		if err := kept.UnmarshalJSON([]byte(text)); err == nil {
			t.Errorf("%s: accepted", name)
		}
		if !reflect.DeepEqual(kept, h) {
			t.Errorf("%s: the target changed", name)
		}
	}
}

func TestStrings(t *testing.T) {
	got := sample(t).String()
	want := `#0 c0 [1ms, 3ms] write(x, "1")
#1 c1 [2ms, 4ms] cas(x, "1" -> "2") = ? (timeout)
#2 c0 [5ms, 7ms] delete(y) failed (refused)
#3 c1 [6ms, 8ms] read(x) = "2"
#4 c1 [9ms, ...] read(y) = ?
`
	if got != want {
		t.Errorf("got\n%s", got)
	}
	for _, tt := range []struct {
		op   Op
		want string
	}{
		{Op{Call: Call{Do: Read}, Outcome: OK}, "read() = nothing"},
		{Op{Call: Call{Do: Write, Value: "v"}, Outcome: OK}, `write("v")`},
		{Op{Call: Call{Do: CAS}, Outcome: OK}, `cas("" -> "") = false`},
		{Op{Call: Call{Do: Dequeue, Key: "q"}, Outcome: OK, Reply: Reply{"a", true}}, `dequeue(q) = "a"`},
		{Op{Call: Call{Do: Acquire, Key: "l", Value: "me"}, Outcome: OK, Reply: Reply{OK: true}}, `acquire(l, "me") = true`},
	} {
		if got := tt.op.Describe(); got != tt.want {
			t.Errorf("got %s, want %s", got, tt.want)
		}
	}
}

// record drives a recorder with random events and returns what it wrote.
func record(seed uint64) History {
	rnd := rng.New(seed)
	now := time.Duration(0)
	r := NewRecorder(func() time.Duration { return now })
	var open []int
	for range rnd.Intn(60) {
		now += rnd.Duration(0, 2*time.Millisecond)
		if len(open) == 0 || rnd.Chance(0.5) {
			open = append(open, r.Invoke(rnd.Intn(4), Call{Do: Write, Key: rng.Pick(rnd, []string{"", "k", "é"}), Value: "<&>"}))
			continue
		}
		i := rnd.Intn(len(open))
		id := open[i]
		open = append(open[:i], open[i+1:]...)
		var err error
		switch rnd.Intn(3) {
		case 0:
			err = r.OK(id, Reply{OK: rnd.Chance(0.5)})
		case 1:
			err = r.Fail(id, "no")
		default:
			err = r.Info(id, "")
		}
		if err != nil {
			panic(err)
		}
	}
	return r.History()
}

// Whatever the recorder is told, the history is valid, survives JSON, and is the
// same every time.
func TestRandomRecordings(t *testing.T) {
	for seed := range uint64(500) {
		h := record(seed)
		if err := h.Validate(); err != nil {
			t.Fatalf("seed %d: %v\n%v", seed, err, h)
		}
		data, err := json.Marshal(h)
		must(t, err)
		var back History
		must(t, json.Unmarshal(data, &back))
		if len(h)+len(back) > 0 && !reflect.DeepEqual(h, back) {
			t.Fatalf("seed %d: JSON changed\n%vto\n%v", seed, h, back)
		}
		if again := record(seed); !reflect.DeepEqual(h, again) {
			t.Fatalf("seed %d gave two histories", seed)
		}
	}
	if reflect.DeepEqual(record(1), record(2)) {
		t.Error("seeds 1 and 2 gave the same history")
	}
}

func FuzzJSON(f *testing.F) {
	for seed := range uint64(5) {
		data, err := json.Marshal(record(seed))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(data)
	}
	f.Add([]byte(`[{"id":0,"do":"read","outcome":"info","invoke":{"pos":1,"at":"-0s"}}]`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var h History
		if json.Unmarshal(data, &h) != nil {
			return
		}
		must(t, h.Validate())
		_ = h.String()
		again, err := json.Marshal(h)
		must(t, err)
		var back History
		must(t, json.Unmarshal(again, &back))
		if len(h) > 0 && !reflect.DeepEqual(h, back) {
			t.Errorf("%v became %v", h, back)
		}
	})
}
