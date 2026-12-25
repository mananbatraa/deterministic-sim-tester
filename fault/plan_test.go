package fault

import (
	"encoding/json"
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
)

const ms = time.Millisecond

func ids(xs ...sim.NodeID) []sim.NodeID { return xs }

// fill sets every field reachable from v to a value that is not zero and that
// no other field has. A field of a new type makes the test fail.
func fill(t *testing.T, v reflect.Value, n *int) {
	t.Helper()
	*n++
	switch v.Kind() {
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fill(t, v.Elem(), n)
	case reflect.Struct:
		for i := range v.NumField() {
			fill(t, v.Field(i), n)
		}
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 2, 2))
		fill(t, v.Index(0), n)
		fill(t, v.Index(1), n)
	case reflect.String:
		v.SetString(strings.Repeat("s", *n))
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(int64(*n))
	case reflect.Float64:
		v.SetFloat(1 / float64(*n))
	default:
		t.Fatalf("cannot fill a %v", v.Type())
	}
}

func fullPlan(t *testing.T) Plan {
	var p Plan
	n := 0
	fill(t, reflect.ValueOf(&p).Elem(), &n)
	return p
}

// Nothing may get lost in the JSON form, not even a field that is added later.
func TestJSONKeepsEveryField(t *testing.T) {
	want := fullPlan(t)
	b, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	var got Plan
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v\nvia %s", got, want, b)
	}
}

func TestCloneSharesNothing(t *testing.T) {
	p, want := fullPlan(t), fullPlan(t)
	c := p.Clone()
	if !reflect.DeepEqual(c, want) {
		t.Fatalf("the clone differs: %+v", c)
	}
	var wreck func(v reflect.Value)
	wreck = func(v reflect.Value) {
		switch v.Kind() {
		case reflect.Pointer:
			wreck(v.Elem())
		case reflect.Struct:
			for i := range v.NumField() {
				wreck(v.Field(i))
			}
		case reflect.Slice:
			for i := range v.Len() {
				wreck(v.Index(i))
			}
		default:
			v.SetZero()
		}
	}
	wreck(reflect.ValueOf(&c).Elem())
	if !reflect.DeepEqual(p, want) {
		t.Errorf("changing the clone changed the plan: %+v", p)
	}
	if empty := (Plan{}).Clone(); !reflect.DeepEqual(empty, Plan{}) {
		t.Errorf("clone of nothing: %+v", empty)
	}
}

func TestJSONFormat(t *testing.T) {
	p := Plan{
		Heal:    10 * time.Second,
		Buggify: &sim.Buggify{Fire: 0.25, Only: []string{"flush"}},
		Faults: []Fault{
			{At: 1500 * ms, For: time.Minute, Crash: ids(0, 2)},
			{At: 0, Net: &net.Fault{Name: "split", Links: []net.Link{{From: 0, To: 1}}, Block: true}},
			{At: 2 * time.Second, For: 5, Clock: &clock.Fault{Everywhere: true, Jump: -time.Hour, Drift: 200 * clock.PPM}},
			{At: 3 * time.Second, Flip: &Flip{Node: 0, Bits: 1}},
		},
	}
	want := `{"heal":"10s","buggify":{"fire":0.25,"only":["flush"]},"faults":[` +
		`{"at":"1.5s","for":"1m0s","crash":[0,2]},` +
		`{"at":"0s","net":{"name":"split","links":["n0>n1"],"block":true}},` +
		`{"at":"2s","for":"5ns","clock":{"everywhere":true,"jump":"-1h0m0s","driftPPB":200000}},` +
		`{"at":"3s","flip":{"node":0,"bits":1}}]}`
	var got strings.Builder
	enc := json.NewEncoder(&got)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(p); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(got.String()) != want {
		t.Errorf("got  %s\nwant %s", got.String(), want)
	}
	if got, _ := json.Marshal(Plan{}); string(got) != `{"faults":[]}` {
		t.Errorf("empty plan: %s", got)
	}
}

func TestJSONExtremes(t *testing.T) {
	for _, d := range []time.Duration{1, 999, 1001, 1<<53 + 1, math.MaxInt64, math.MaxInt64 - 1, math.MinInt64, -1} {
		p := Plan{Heal: d, Buggify: &sim.Buggify{Activate: math.Nextafter(0.1, 1), Fire: math.SmallestNonzeroFloat64}}
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatal(err)
		}
		var got Plan
		if err := json.Unmarshal(b, &got); err != nil {
			t.Fatal(err)
		}
		if got.Heal != d || !reflect.DeepEqual(got.Buggify, p.Buggify) {
			t.Errorf("%s became %+v", b, got)
		}
	}
}

func TestJSONErrors(t *testing.T) {
	for _, bad := range []string{
		``, `[]`, `{"faults":[{"at":"1s","crsh":[1]}]}`, `{"faults":[{"at":5}]}`, `{"faults":[{"at":"5"}]}`,
		`{"heal":"soon"}`, `{"faults":[{"at":"1s","net":{"links":["n0-n1"]}}]}`, `{"faults":[{"at":"1s","net":{"links":["n0>n0"]}}]}`,
		`{"faults":[]} {}`, `{"faults":[]`,
	} {
		p := Plan{Heal: 7}
		if err := p.UnmarshalJSON([]byte(bad)); err == nil || p.Heal != 7 {
			t.Errorf("%s: err %v, plan %+v", bad, err, p)
		}
	}
	bad := Plan{Faults: []Fault{{Net: &net.Fault{Links: []net.Link{{From: 1, To: 1}}}}}}
	if b, err := json.Marshal(bad); err == nil {
		t.Errorf("a link to itself was written as %s", b)
	}
}

func TestValidate(t *testing.T) {
	block := &net.Fault{Everywhere: true, Block: true}
	for _, tt := range []struct {
		name string
		plan Plan
		want string // "" if the plan is fine
	}{
		{"empty", Plan{}, ""},
		{"one of each", Plan{Heal: 10, Buggify: &sim.Buggify{}, Faults: []Fault{
			{Crash: ids(0)}, {Kill: ids(1, 2)}, {Stop: ids(1)}, {Pause: ids(2)}, {Net: block},
			{Clock: &clock.Fault{Everywhere: true, Jump: 1}}, {Disk: &disk.Fault{Everywhere: true, Full: true}},
			{At: 9, For: 100, Crash: ids(0)}, {Flip: &Flip{Bits: 1}},
		}}, ""},
		{"negative heal", Plan{Heal: -1}, "Heal is negative"},
		{"negative start", Plan{Faults: []Fault{{At: -1, Net: block}}}, "At is negative"},
		{"negative duration", Plan{Faults: []Fault{{For: -1, Net: block}}}, "For is negative"},
		{"begins when healed", Plan{Heal: 5, Faults: []Fault{{At: 5, Net: block}}}, "begins at 5ns, but the plan heals"},
		{"never heals", Plan{Faults: []Fault{{At: 5, Net: block}}}, ""},
		{"no action", Plan{Faults: []Fault{{Net: block}, {At: 1}}}, "entry 1 (nothing): the entry has 0 actions"},
		{"two actions", Plan{Faults: []Fault{{Net: block, Crash: ids(0)}}}, "2 actions"},
		{"unknown node", Plan{Faults: []Fault{{Crash: ids(3)}}}, "unknown node n3"},
		{"negative node", Plan{Faults: []Fault{{Kill: ids(-1)}}}, "unknown node"},
		{"node twice", Plan{Faults: []Fault{{Pause: ids(1, 2, 1)}}}, "n1 is listed twice"},
		{"unknown node to stop", Plan{Faults: []Fault{{Stop: ids(3)}}}, "unknown node n3"},
		{"bad network fault", Plan{Faults: []Fault{{Net: &net.Fault{Everywhere: true}}}}, "no effect"},
		{"bad clock fault", Plan{Faults: []Fault{{Clock: &clock.Fault{Nodes: ids(9), Jump: 1}}}}, "unknown node n9"},
		{"bad disk fault", Plan{Faults: []Fault{{Disk: &disk.Fault{Nodes: ids(0), SyncError: 2}}}}, "SyncError is 2"},
		{"flip without bits", Plan{Faults: []Fault{{Flip: &Flip{}}}}, "a flip of 0 bits"},
		{"flip with too many bits", Plan{Faults: []Fault{{Flip: &Flip{Bits: 1 << 21}}}}, "a flip of 2097152 bits"},
		{"flip on an unknown node", Plan{Faults: []Fault{{Flip: &Flip{Node: 3, Bits: 1}}}}, "unknown node"},
		{"flip with a duration", Plan{Faults: []Fault{{For: 1, Flip: &Flip{Bits: 1}}}}, "no duration"},
		{"bad buggify", Plan{Buggify: &sim.Buggify{Fire: 2}}, "Fire is 2"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.plan.Validate(3)
			if tt.want == "" && err != nil || tt.want != "" && (err == nil || !strings.Contains(err.Error(), tt.want)) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestString(t *testing.T) {
	p := Plan{
		Heal: time.Minute, Buggify: &sim.Buggify{Activate: 0.25, Fire: 0.5, Only: []string{"a", "b"}},
		Faults: []Fault{
			{At: ms, For: 2 * ms, Crash: ids(0, 1)},
			{Kill: ids(2)},
			{Stop: ids(2, 0)},
			{Pause: ids(1)},
			{Net: &net.Fault{Name: "split", Links: []net.Link{{From: 0, To: 1}}, Block: true}},
			{Net: &net.Fault{Everywhere: true, Loss: 0.5}},
			{Clock: &clock.Fault{Nodes: ids(1), Jump: time.Hour}},
			{Disk: &disk.Fault{Nodes: ids(1), Full: true}},
			{At: 5, Flip: &Flip{Node: 1, Bits: 3}},
			{At: 5, Flip: &Flip{Node: 1, File: "log", Bits: 1}},
			{},
		},
	}
	want := `1ms for 2ms: crash (n0 n1)
0s to the end: kill (n2)
0s to the end: shutdown (n2 n0)
0s to the end: pause (n1)
0s to the end: split (block: n0>n1)
0s to the end: network fault (loss 0.5: all links)
0s to the end: clock fault (jump +1h0m0s: n1)
0s to the end: disk fault (full: n1)
5ns: bit flip (3 bits: n1 any file)
5ns: bit flip (1 bits: n1 log)
0s to the end: nothing
buggify: activate 0.25, fire 0.5, only a b
1m0s: heal`
	if got := p.String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
	if got := (Plan{}).String(); got != "" {
		t.Errorf("empty plan: %q", got)
	}
}

func FuzzPlanJSON(f *testing.F) {
	f.Add([]byte(`{"heal":"10s","faults":[{"at":"1.5s","crash":[0]},{"at":"1h","net":{"links":["n0>n1"],"loss":0.1}}]}`))
	f.Add([]byte(`null`))
	f.Fuzz(func(t *testing.T, data []byte) {
		var p Plan
		if json.Unmarshal(data, &p) != nil {
			return
		}
		_ = p.Validate(3)
		_ = p.String()
		b, err := json.Marshal(p)
		if err != nil {
			t.Fatalf("cannot write what was read from %q: %v", data, err)
		}
		var again Plan
		if err := json.Unmarshal(b, &again); err != nil {
			t.Fatal(err)
		}
		c, err := json.Marshal(again)
		if err != nil || !slices.Equal(b, c) {
			t.Fatalf("%s became %s, %v", b, c, err)
		}
	})
}
