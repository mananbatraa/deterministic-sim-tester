package sim

import (
	"slices"
	"strings"

	"github.com/mananbatraa/deterministic-sim-tester/internal/canon"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

type stableEntry struct {
	key   string
	value []byte
}

// stableData is a node's stable storage, sorted by key.
type stableData struct {
	entries []stableEntry
}

func (d *stableData) find(key string) (int, bool) {
	return slices.BinarySearchFunc(d.entries, key, func(e stableEntry, k string) int {
		return strings.Compare(e.key, k)
	})
}

func (d *stableData) get(key string) ([]byte, bool) {
	i, ok := d.find(key)
	if !ok {
		return nil, false
	}
	return cloneBytes(d.entries[i].value), true
}

// cloneBytes copies b and, unlike slices.Clone, never returns nil, so a
// stored empty value reads back the same however it was written.
func cloneBytes(b []byte) []byte { return append([]byte{}, b...) }

// stable is the view of stableData held by one incarnation.
type stable struct{ c *nodeCtx }

func (s stable) Get(key string) ([]byte, bool) { return s.c.n.stable.get(key) }

func (s stable) Put(key string, value []byte) {
	if !s.c.usable("Stable.Put") {
		return
	}
	d := &s.c.n.stable
	v := cloneBytes(value)
	if i, ok := d.find(key); ok {
		d.entries[i].value = v
	} else {
		d.entries = slices.Insert(d.entries, i, stableEntry{key: key, value: v})
	}
	s.c.s.emitNode(s.c.n, trace.Event{Kind: trace.KindPersist, Name: key, Digest: canon.Hash64(v)})
}

func (s stable) Delete(key string) bool {
	if !s.c.usable("Stable.Delete") {
		return false
	}
	d := &s.c.n.stable
	i, ok := d.find(key)
	if !ok {
		return false
	}
	d.entries = slices.Delete(d.entries, i, i+1)
	s.c.s.emitNode(s.c.n, trace.Event{Kind: trace.KindPersist, Name: key, Detail: "deleted"})
	return true
}

func (s stable) Keys() []string {
	keys := make([]string, len(s.c.n.stable.entries))
	for i, e := range s.c.n.stable.entries {
		keys[i] = e.key
	}
	return keys
}
