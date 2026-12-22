// Package eventq is the simulator's pending-event set: a priority queue
// ordered by (time, insertion sequence).
//
// The sequence number makes the order total, so events scheduled for the same
// instant pop in the order they were pushed and never depend on heap layout.
// Entries can be removed by handle in O(log n), which matters because
// protocols such as Raft reset timers far more often than timers fire: a
// cancelled timer must neither linger in the queue nor drag virtual time
// forward when it would have fired.
package eventq

// Handle names a pushed entry. The zero Handle is never valid. A handle goes
// stale once its entry is popped or removed, and stays stale even after the
// queue reuses the underlying storage.
type Handle struct {
	slot uint32 // slot index + 1, so that the zero Handle is invalid
	gen  uint32
}

type key struct {
	at   int64
	seq  uint64
	slot uint32
}

func (a key) less(b key) bool {
	if a.at != b.at {
		return a.at < b.at
	}
	return a.seq < b.seq
}

type slot[T any] struct {
	pos   int // index in heap, or -1 when free
	gen   uint32
	value T
}

// Queue is a priority queue of T. The zero value is an empty queue ready to
// use. It is not safe for concurrent use.
type Queue[T any] struct {
	heap  []key
	slots []slot[T]
	free  []uint32
	seq   uint64
}

// Len returns the number of pending entries.
func (q *Queue[T]) Len() int { return len(q.heap) }

// Push adds v at time at and returns a handle that can remove it.
func (q *Queue[T]) Push(at int64, v T) Handle {
	var idx uint32
	if n := len(q.free); n > 0 {
		idx = q.free[n-1]
		q.free = q.free[:n-1]
	} else {
		idx = uint32(len(q.slots))
		q.slots = append(q.slots, slot[T]{})
	}
	q.seq++
	s := &q.slots[idx]
	s.value = v
	s.pos = len(q.heap)
	q.heap = append(q.heap, key{at: at, seq: q.seq, slot: idx})
	q.up(s.pos)
	return Handle{slot: idx + 1, gen: s.gen}
}

// PeekTime returns the time of the earliest entry, or false if the queue is
// empty.
func (q *Queue[T]) PeekTime() (int64, bool) {
	if len(q.heap) == 0 {
		return 0, false
	}
	return q.heap[0].at, true
}

// Pop removes and returns the earliest entry, or false if the queue is empty.
func (q *Queue[T]) Pop() (at int64, v T, ok bool) {
	if len(q.heap) == 0 {
		return 0, v, false
	}
	at = q.heap[0].at
	return at, q.removeAt(0), true
}

// Remove deletes the entry named by h and reports whether it was pending.
func (q *Queue[T]) Remove(h Handle) bool {
	if h.slot == 0 || int(h.slot) > len(q.slots) {
		return false
	}
	s := &q.slots[h.slot-1]
	if s.gen != h.gen || s.pos < 0 {
		return false
	}
	q.removeAt(s.pos)
	return true
}

func (q *Queue[T]) removeAt(i int) T {
	idx := q.heap[i].slot
	last := len(q.heap) - 1
	if i != last {
		q.swap(i, last)
	}
	q.heap = q.heap[:last]
	if i != last {
		if !q.down(i) {
			q.up(i)
		}
	}
	s := &q.slots[idx]
	v := s.value
	var zero T
	s.value = zero // drop references so payloads can be collected
	s.pos = -1
	s.gen++
	q.free = append(q.free, idx)
	return v
}

func (q *Queue[T]) swap(i, j int) {
	h := q.heap
	h[i], h[j] = h[j], h[i]
	q.slots[h[i].slot].pos = i
	q.slots[h[j].slot].pos = j
}

func (q *Queue[T]) up(i int) {
	for i > 0 {
		p := (i - 1) / 2
		if !q.heap[i].less(q.heap[p]) {
			return
		}
		q.swap(i, p)
		i = p
	}
}

// down sifts entry i towards the leaves and reports whether it moved.
func (q *Queue[T]) down(i int) bool {
	start := i
	for {
		c := 2*i + 1
		if c >= len(q.heap) {
			break
		}
		if r := c + 1; r < len(q.heap) && q.heap[r].less(q.heap[c]) {
			c = r
		}
		if !q.heap[c].less(q.heap[i]) {
			break
		}
		q.swap(i, c)
		i = c
	}
	return i != start
}
