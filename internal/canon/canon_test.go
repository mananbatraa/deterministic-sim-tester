package canon

import (
	"bytes"
	"errors"
	"fmt"
	"math"
	"testing"
	"time"
)

type inner struct {
	A int
	b string // unexported on purpose: it must count
}

type outer struct {
	P    *inner
	M    map[string]int
	S    []inner
	Any  any
	F    float64
	Raw  []byte
	Arr  [3]uint8
	Flag bool
}

type otherInner struct {
	A int
	b string
}

func enc(t *testing.T, v any) []byte {
	t.Helper()
	b, err := Append(nil, v)
	if err != nil {
		t.Fatalf("Append(%#v): %v", v, err)
	}
	return b
}

func sample() outer {
	m := map[string]int{}
	for i := range 50 {
		m[fmt.Sprint(i)] = i
	}
	return outer{
		P: &inner{1, "x"}, M: m, S: []inner{{2, "y"}}, Any: inner{3, "z"},
		F: 1.5, Raw: []byte("raw"), Arr: [3]uint8{1, 2, 3}, Flag: true,
	}
}

func TestEqualValuesEncodeEqually(t *testing.T) {
	want := enc(t, sample())
	for range 50 { // map iteration order changes between iterations
		if !bytes.Equal(enc(t, sample()), want) {
			t.Fatal("equal values, different encodings")
		}
	}
}

func TestEveryFieldMatters(t *testing.T) {
	base := enc(t, sample())
	for name, mutate := range map[string]func(*outer){
		"pointee":          func(o *outer) { o.P.A++ },
		"unexported field": func(o *outer) { o.P.b = "changed" },
		"nil pointer":      func(o *outer) { o.P = nil },
		"map value":        func(o *outer) { o.M["7"] = 70 },
		"map key":          func(o *outer) { delete(o.M, "7"); o.M["x7"] = 7 },
		"slice element":    func(o *outer) { o.S[0].A++ },
		"slice length":     func(o *outer) { o.S = append(o.S, inner{}) },
		"interface type":   func(o *outer) { o.Any = otherInner{3, "z"} },
		"interface nil":    func(o *outer) { o.Any = nil },
		"float":            func(o *outer) { o.F = math.Nextafter(o.F, 2) },
		"bytes":            func(o *outer) { o.Raw[0]++ },
		"array":            func(o *outer) { o.Arr[2]++ },
		"bool":             func(o *outer) { o.Flag = false },
	} {
		o := sample()
		mutate(&o)
		if bytes.Equal(enc(t, o), base) {
			t.Errorf("%s: change not visible in encoding", name)
		}
	}
}

func TestDistinctValuesStayDistinct(t *testing.T) {
	values := []any{
		nil, 0, 1, -1, int64(1), uint(1), "", "1", "ab", true, false, 1.0,
		[]string{"a", "bc"}, []string{"ab", "c"}, []string(nil), []string{},
		map[string]int(nil), map[string]int{}, [2]int{1, 2}, []int{1, 2},
		inner{1, ""}, otherInner{1, ""}, &inner{1, ""}, (*inner)(nil),
		complex(1, 2), complex(2, 1), math.NaN(), math.Inf(1), 0.0, math.Copysign(0, -1),
	}
	seen := map[string]int{}
	for i, v := range values {
		k := string(enc(t, v))
		if j, dup := seen[k]; dup {
			t.Errorf("values %d (%#v) and %d (%#v) share an encoding", j, values[j], i, v)
		}
		seen[k] = i
	}
}

func TestNaNMapKeysAreStable(t *testing.T) {
	mk := func() map[float64]int {
		m := map[float64]int{}
		for i := range 10 {
			m[math.NaN()] = i
		}
		return m
	}
	want := enc(t, mk())
	for range 20 {
		if !bytes.Equal(enc(t, mk()), want) {
			t.Fatal("NaN keys make the encoding unstable")
		}
	}
}

func TestTimeEncodesTheInstantOnly(t *testing.T) {
	now := time.Now() // has a monotonic reading and the local zone
	if !bytes.Equal(enc(t, now), enc(t, now.UTC().Round(0))) {
		t.Fatal("same instant, different encodings")
	}
	if bytes.Equal(enc(t, now), enc(t, now.Add(1))) {
		t.Fatal("one nanosecond apart, same encoding")
	}
}

func TestUnsupportedValues(t *testing.T) {
	type hidden struct{ at time.Time }
	for name, v := range map[string]any{
		"func":            func() {},
		"chan":            make(chan int),
		"nested func":     struct{ F func() }{},
		"func in map":     map[string]any{"f": func() {}},
		"unexported time": hidden{time.Unix(1, 0)},
	} {
		prefix := []byte("keep")
		got, err := Append(prefix, v)
		if !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s: err = %v, want ErrUnsupported", name, err)
		}
		if string(got) != "keep" {
			t.Errorf("%s: dst changed on error: %q", name, got)
		}
	}
}

func TestCyclesAreErrors(t *testing.T) {
	type node struct{ Next *node }
	n := &node{}
	n.Next = n
	if _, err := Append(nil, n); !errors.Is(err, ErrTooDeep) {
		t.Fatalf("err = %v, want ErrTooDeep", err)
	}
	s := []any{nil}
	s[0] = s
	if _, err := Append(nil, s); !errors.Is(err, ErrTooDeep) {
		t.Fatalf("err = %v, want ErrTooDeep", err)
	}
}

func FuzzStringsAreSelfDelimiting(f *testing.F) {
	f.Add("a", "bc", "ab", "c")
	f.Fuzz(func(t *testing.T, a, b, c, d string) {
		x, y := enc(t, [2]string{a, b}), enc(t, [2]string{c, d})
		if bytes.Equal(x, y) != (a == c && b == d) {
			t.Fatalf("[%q %q] vs [%q %q]: encodings equal = %v", a, b, c, d, bytes.Equal(x, y))
		}
	})
}

func BenchmarkAppendSmallStruct(b *testing.B) {
	msg := any(struct {
		Term, Index uint64
		Leader      int
		Data        []byte
	}{3, 99, 1, []byte("payload")})
	var buf []byte
	b.ReportAllocs()
	for b.Loop() {
		buf, _ = Append(buf[:0], msg)
	}
}
