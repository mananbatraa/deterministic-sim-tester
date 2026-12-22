package trace

import (
	"reflect"
	"strings"
	"testing"
)

func ev(seq uint64) Event {
	return Event{Seq: seq, At: 10, Kind: KindSend, Node: 1, Peer: 2, Lamport: 3, Ref: 4, Name: "Ping", Digest: 5, Detail: "d"}
}

func hashOf(events ...Event) Hash {
	h := NewHasher()
	for _, e := range events {
		h.Emit(e)
	}
	return h.Sum(nil)
}

// Every field must reach the hash. Reflection makes the test fail when a new
// field is added to Event but forgotten in Hasher.Emit.
func TestHashCoversEveryField(t *testing.T) {
	base := hashOf(ev(1))
	typ := reflect.TypeFor[Event]()
	for i := range typ.NumField() {
		e := ev(1)
		f := reflect.ValueOf(&e).Elem().Field(i)
		switch {
		case f.CanInt():
			f.SetInt(f.Int() + 1)
		case f.CanUint():
			f.SetUint(f.Uint() + 1)
		case f.Kind() == reflect.String:
			f.SetString(f.String() + "x")
		default:
			t.Fatalf("test cannot mutate field %s", typ.Field(i).Name)
		}
		if hashOf(e) == base {
			t.Errorf("changing %s does not change the hash", typ.Field(i).Name)
		}
	}
}

func TestHashIsOrderSensitiveAndUnambiguous(t *testing.T) {
	a, b := ev(1), ev(2)
	if hashOf(a, b) == hashOf(b, a) {
		t.Fatal("order does not matter")
	}
	x, y := ev(1), ev(1)
	x.Name, x.Detail = "ab", "c"
	y.Name, y.Detail = "a", "bc"
	if hashOf(x) == hashOf(y) {
		t.Fatal("string boundaries are ambiguous")
	}
}

// The hash is compared across machines and releases, so its value is pinned.
func TestHashGolden(t *testing.T) {
	if got, want := hashOf(ev(1), ev(2)).String(), "b03228c812ff75d64619daa11eae2f37"; got != want {
		t.Fatalf("hash = %s, want %s", got, want)
	}
}

func TestSumDoesNotDisturbHasher(t *testing.T) {
	h := NewHasher()
	h.Emit(ev(1))
	first := h.Sum([]byte("extra"))
	if first != h.Sum([]byte("extra")) {
		t.Fatal("Sum is not repeatable")
	}
	if first == h.Sum(nil) {
		t.Fatal("extra bytes ignored")
	}
	h.Emit(ev(2))
	if h.Sum(nil) != hashOf(ev(1), ev(2)) {
		t.Fatal("Sum disturbed later events")
	}
}

func TestCompare(t *testing.T) {
	long := []Event{ev(1), ev(2), ev(3), ev(4), ev(5), ev(6), ev(7), ev(8)}
	if d := Compare(long, append([]Event(nil), long...)); d != nil {
		t.Fatalf("identical traces diverge: %v", d)
	}
	if d := Compare(nil, nil); d != nil {
		t.Fatalf("empty traces diverge: %v", d)
	}

	changed := append([]Event(nil), long...)
	changed[6].Name = "Pong"
	d := Compare(long, changed)
	if d == nil || d.Index != 6 || d.A.Name != "Ping" || d.B.Name != "Pong" {
		t.Fatalf("divergence = %+v", d)
	}
	if len(d.Before) != contextEvents || d.Before[contextEvents-1] != long[5] {
		t.Fatalf("context = %v", d.Before)
	}

	d = Compare(long[:3], long)
	if d == nil || d.Index != 3 || d.A != nil || d.B == nil {
		t.Fatalf("prefix divergence = %+v", d)
	}
	if s := d.String(); !strings.Contains(s, "A (trace ended)") || !strings.Contains(s, "event 4") {
		t.Fatalf("String() = %s", s)
	}
}

func TestKindNames(t *testing.T) {
	seen := map[string]bool{}
	for k := KindBoot; k <= KindDiskCrash; k++ {
		s := k.String()
		if strings.HasPrefix(s, "kind(") || seen[s] {
			t.Errorf("kind %d has missing or duplicate name %q", k, s)
		}
		seen[s] = true
	}
	if got := Kind(200).String(); got != "kind(200)" {
		t.Errorf("unknown kind = %q", got)
	}
}

func TestEventString(t *testing.T) {
	got := ev(1).String()
	want := `#1 10ns send n1 peer=n2 Ping ref=4 digest=0000000000000005 "d"`
	if got != want {
		t.Fatalf("String = %s, want %s", got, want)
	}
	got = Event{Seq: 2, Kind: KindControl, Node: NoNode, Peer: NoNode}.String()
	if got != "#2 0s control" {
		t.Fatalf("String = %s", got)
	}
}

func TestSinks(t *testing.T) {
	var r Recorder
	var n int
	for _, s := range []Sink{&r, SinkFunc(func(Event) { n++ })} {
		s.Emit(ev(1))
	}
	if len(r.Events) != 1 || n != 1 {
		t.Fatalf("recorded %d, counted %d", len(r.Events), n)
	}
}
