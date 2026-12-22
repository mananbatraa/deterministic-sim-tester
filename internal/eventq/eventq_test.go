package eventq

import (
	"slices"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

func TestEmptyQueue(t *testing.T) {
	var q Queue[int]
	if _, _, ok := q.Pop(); ok {
		t.Fatal("Pop on empty queue returned an entry")
	}
	if _, ok := q.PeekTime(); ok {
		t.Fatal("PeekTime on empty queue returned a time")
	}
	if q.Remove(Handle{}) {
		t.Fatal("zero handle removed something")
	}
}

func TestTiesPopInPushOrder(t *testing.T) {
	var q Queue[int]
	for i := range 1000 {
		q.Push(5, i)
	}
	for i := range 1000 {
		at, v, ok := q.Pop()
		if !ok || at != 5 || v != i {
			t.Fatalf("pop %d = (%d, %d, %v)", i, at, v, ok)
		}
	}
}

func TestStaleHandles(t *testing.T) {
	var q Queue[string]
	a := q.Push(1, "a")
	if !q.Remove(a) {
		t.Fatal("live handle not removed")
	}
	if q.Remove(a) {
		t.Fatal("handle removed twice")
	}
	b := q.Push(1, "b") // reuses a's slot
	if q.Remove(a) {
		t.Fatal("stale handle removed the entry that reused its slot")
	}
	q.Pop()
	if q.Remove(b) {
		t.Fatal("popped handle still removable")
	}
	if q.Remove(Handle{slot: 99}) {
		t.Fatal("out-of-range handle removed something")
	}
}

func TestSteadyStateDoesNotAllocate(t *testing.T) {
	var q Queue[int]
	for i := range 64 {
		q.Push(int64(i), i)
	}
	next := int64(64)
	if n := testing.AllocsPerRun(1000, func() {
		q.Pop()
		q.Push(next, 0)
		next++
	}); n != 0 {
		t.Fatalf("%v allocations per push/pop, want 0", n)
	}
}

// model is the obviously correct queue: a slice kept in stable sorted order.
type model struct {
	entries []modelEntry
}

type modelEntry struct {
	at int64
	id int
	h  Handle
}

func (m *model) push(e modelEntry) {
	i := len(m.entries)
	for i > 0 && m.entries[i-1].at > e.at {
		i--
	}
	m.entries = slices.Insert(m.entries, i, e)
}

func runAgainstModel(t *testing.T, ops []byte) {
	t.Helper()
	var q Queue[int]
	var m model
	var dead []Handle
	id := 0
	pop := func() {
		at, v, ok := q.Pop()
		if ok != (len(m.entries) > 0) {
			t.Fatalf("Pop ok = %v with %d modelled entries", ok, len(m.entries))
		}
		if !ok {
			return
		}
		want := m.entries[0]
		m.entries = m.entries[1:]
		if at != want.at || v != want.id {
			t.Fatalf("Pop = (%d, %d), want (%d, %d)", at, v, want.at, want.id)
		}
		dead = append(dead, want.h)
	}
	for i := 0; i+1 < len(ops); i += 2 {
		arg := ops[i+1]
		switch ops[i] % 4 {
		case 0, 1:
			at := int64(arg % 16) // few distinct times, so ties are common
			m.push(modelEntry{at: at, id: id, h: q.Push(at, id)})
			id++
		case 2:
			pop()
		case 3:
			if len(m.entries) > 0 {
				j := int(arg) % len(m.entries)
				h := m.entries[j].h
				if !q.Remove(h) {
					t.Fatal("live handle not removed")
				}
				m.entries = slices.Delete(m.entries, j, j+1)
				dead = append(dead, h)
			}
			if len(dead) > 0 && q.Remove(dead[int(arg)%len(dead)]) {
				t.Fatal("dead handle removed an entry")
			}
		}
		if q.Len() != len(m.entries) {
			t.Fatalf("Len = %d, want %d", q.Len(), len(m.entries))
		}
		if at, ok := q.PeekTime(); ok && at != m.entries[0].at {
			t.Fatalf("PeekTime = %d, want %d", at, m.entries[0].at)
		}
	}
	for len(m.entries) > 0 {
		pop()
	}
}

func TestMatchesModel(t *testing.T) {
	for seed := range uint64(300) {
		r := rng.New(seed)
		ops := make([]byte, 2*r.IntRange(1, 600))
		_, _ = r.Read(ops)
		runAgainstModel(t, ops)
	}
}

func FuzzMatchesModel(f *testing.F) {
	f.Add([]byte{0, 3, 0, 1, 3, 0, 2, 0})
	f.Add([]byte{0, 5, 0, 5, 0, 5, 3, 1, 2, 0, 0, 5, 2, 0})
	f.Fuzz(func(t *testing.T, ops []byte) {
		if len(ops) > 4096 {
			t.Skip()
		}
		runAgainstModel(t, ops)
	})
}

func BenchmarkPushPop(b *testing.B) {
	var q Queue[int]
	r := rng.New(1)
	for range 1024 {
		q.Push(int64(r.Uint64n(1<<20)), 0)
	}
	b.ReportAllocs()
	for b.Loop() {
		at, _, _ := q.Pop()
		q.Push(at+int64(r.Uint64n(1<<20)), 0)
	}
}
