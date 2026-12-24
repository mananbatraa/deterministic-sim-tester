package wasm

import (
	"math/bits"
	"sync" //dst:allow simulations that run in parallel share spare memory, which is always zero

	"github.com/tetratelabs/wazero/experimental"
)

// The memory of an instance takes several megabytes and grows in small steps. By default
// each step copies all of it, and each crash of a node leaves it to the garbage collector.
// So it comes from here: it has room to grow and is used again by later instances.

// The smallest and the largest capacity that is kept for later, as powers of two.
const (
	minMemoryBits = 22 // 4 MiB
	maxMemoryBits = 26
)

// spare has memory that is all zero, by the power of two of its capacity.
var spare [maxMemoryBits + 1]sync.Pool

// memory is the memory of one instance. It implements experimental.LinearMemory.
type memory struct {
	max uint64
	buf []byte // everything between len and cap is zero
}

func allocate(_, maxSize uint64) experimental.LinearMemory { return &memory{max: maxSize} }

// Reallocate implements experimental.LinearMemory.
func (m *memory) Reallocate(size uint64) []byte {
	if size > m.max {
		return nil
	}
	if size > uint64(cap(m.buf)) {
		bigger := takeMemory(size, m.max)
		copy(bigger, m.buf)
		m.Free()
		m.buf = bigger
	}
	m.buf = m.buf[:max(size, uint64(len(m.buf)))]
	return m.buf[:size:size]
}

// Free implements experimental.LinearMemory.
func (m *memory) Free() {
	buf := m.buf
	m.buf = nil
	// Only capacities that are a power of two are of use to others.
	if n := bits.Len(uint(cap(buf))) - 1; n >= minMemoryBits && n <= maxMemoryBits && cap(buf) == 1<<n {
		clear(buf)
		buf = buf[:0]
		spare[n].Put(&buf)
	}
}

// takeMemory returns zeros with the length size, and with room for more.
func takeMemory(size, limit uint64) []byte {
	n := max(bits.Len64(size-1), minMemoryBits)
	if n > maxMemoryBits {
		return make([]byte, size, min(1<<n, limit))
	}
	if old, ok := spare[n].Get().(*[]byte); ok {
		return (*old)[:size]
	}
	return make([]byte, size, 1<<n)
}
