package wasm

import (
	"bytes"
	"testing"
)

func TestMemoryGrowsAndIsClean(t *testing.T) {
	const mb = 1 << 20
	zero := func(b []byte) bool { return len(bytes.Trim(b, "\x00")) == 0 }
	fill := func(b []byte) {
		for i := range b {
			b[i] = 7
		}
	}
	for round := range 5 { // later rounds get the memory of earlier ones
		m := allocate(0, 100*mb)
		filled := 0
		for _, size := range []int{1 * mb, 3 * mb, 4 * mb, 5 * mb, 20 * mb, 70 * mb, 100 * mb} {
			b := m.Reallocate(uint64(size))
			if len(b) != size || cap(b) != size {
				t.Fatalf("round %d: got %d bytes with room for %d, want %d", round, len(b), cap(b), size)
			}
			if !zero(b[filled:]) {
				t.Fatalf("round %d: the new part of %d bytes is not empty", round, size)
			}
			if filled > 0 && (b[0] != 7 || b[filled-1] != 7) {
				t.Fatalf("round %d: growing to %d bytes lost something", round, size)
			}
			fill(b)
			filled = size
		}
		if m.Reallocate(100*mb+1) != nil {
			t.Error("more than the limit")
		}
		m.Free()
	}
	// A small one, whose memory was full before.
	m := allocate(0, 100*mb)
	for _, size := range []uint64{4 * mb, 64 * mb} {
		if !zero(m.Reallocate(size)) {
			t.Errorf("%d bytes are not empty", size)
		}
	}
	m.Free()
}
