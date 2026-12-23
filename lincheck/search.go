package lincheck

import (
	"encoding/binary"
	"math"
	"math/bits"
	"slices"

	"github.com/mananbatraa/deterministic-sim-tester/history"
)

const noLimit = math.MaxInt

// entry is the invocation or the return of a known operation, in the list of
// those that are not yet in order.
type entry struct {
	op   *history.Op
	pos  int
	call bool

	prev, next *entry

	// For invocations: the return, and the number among all known operations.
	ret   *entry
	index int
}

func (e *entry) unlink() {
	e.prev.next = e.next
	if e.next != nil {
		e.next.prev = e.prev
	}
}

func (e *entry) relink() {
	e.prev.next = e
	if e.next != nil {
		e.next.prev = e
	}
}

// option is an operation with an unknown outcome. It may be put in order at any
// time after its invocation.
type option struct {
	op   *history.Op
	twin int // index of the previous option with an equal call, or -1
}

// way is a state that can be reached by using options.
type way struct {
	state State
	key   string
	used  bitset // all options used so far
	path  []int  // those used since the last known operation
}

// frame is a node of the search tree: a set of known operations in order. Its
// ways are the states in which the next known operation may find the object. The
// first uses no further option. The others are added when those before them have
// led nowhere, and use more and more options.
type frame struct {
	ways []way
	at   int    // the way being tried
	next *entry // the known operation to try next

	entry *entry // the operation that led here, nil at the root
	order int    // length of search.order before that
}

// search looks for an order of the operations on one object.
type search struct {
	head    entry // before the first entry
	options []option
	stack   []frame
	order   []*history.Op

	left  int    // known operations that are not in the order
	known bitset // those that are
	base  int    // words of known before this one are full
	done  int    // bits set in known
	// seen has, for each set of known operations and state, the sets of options
	// that were used to get there. None contains another.
	seen map[string][]bitset
	buf  []byte

	steps, maxSteps int

	// furthest is the position of the latest return that some order reached but
	// could not get past.
	furthest int
	// onDeadEnd, if set, is called when there is no known operation left to try
	// after an order and a way, because ret comes next.
	onDeadEnd func(w *way, ret *entry)
}

// newSearch prepares a search that knows only what had happened at position
// limit: later invocations are left out, and later replies unknown.
func newSearch(init State, ops []*history.Op, limit, maxSteps int) *search {
	s := &search{seen: map[string][]bitset{}, maxSteps: maxSteps}
	var entries []*entry
	twins := map[history.Call]int{}
	for _, op := range ops { // sorted by invocation
		if op.Outcome == history.Fail || op.Invoke.Pos > limit {
			continue
		}
		if op.Outcome == history.OK && op.Return.Pos <= limit {
			ret := &entry{op: op, pos: op.Return.Pos}
			entries = append(entries, &entry{op: op, pos: op.Invoke.Pos, call: true, ret: ret, index: s.left}, ret)
			s.left++
			continue
		}
		o := option{op: op, twin: -1}
		if twin, ok := twins[op.Call]; ok {
			o.twin = twin
		}
		twins[op.Call] = len(s.options)
		s.options = append(s.options, o)
	}
	slices.SortFunc(entries, func(a, b *entry) int { return a.pos - b.pos })
	last := &s.head
	for _, e := range entries {
		last.next, e.prev = e, last
		last = e
	}
	s.known = newBitset(s.left)
	root := way{state: init, key: init.Key(), used: newBitset(len(s.options))}
	s.remember(root.key, root.used)
	s.stack = []frame{{ways: []way{root}, next: s.head.next}}
	return s
}

// run looks for an order. If it finds one, it is in s.order.
func (s *search) run() Verdict {
	for s.left > 0 {
		f := &s.stack[len(s.stack)-1]
		// There is a return in the list as long as known operations are left.
		if e := f.next; e.call {
			if !s.step() {
				return Unknown
			}
			f.next = e.next
			s.try(f, e)
			continue
		}
		ret := f.next
		s.furthest = max(s.furthest, ret.pos)
		if s.onDeadEnd != nil {
			s.onDeadEnd(&f.ways[f.at], ret)
		}
		if !s.expand(f, ret.pos) {
			return Unknown
		}
		f.at++
		f.next = s.head.next
		if f.at < len(f.ways) {
			continue
		}
		if len(s.stack) == 1 {
			return Illegal
		}
		s.pop()
	}
	return Linearizable
}

func (s *search) step() bool {
	if s.steps == s.maxSteps {
		return false
	}
	s.steps++
	return true
}

// try puts a known operation next in the order, if the model allows it and it
// leads to something new.
func (s *search) try(f *frame, e *entry) {
	w := &f.ways[f.at]
	next, ok := w.state.Step(e.op.Call, &e.op.Reply)
	if !ok {
		return
	}
	s.mark(e.index)
	key := next.Key()
	if !s.remember(key, w.used) {
		s.unmark(e.index)
		return
	}
	e.unlink()
	e.ret.unlink()
	s.left--
	length := len(s.order)
	for _, i := range w.path {
		s.order = append(s.order, s.options[i].op)
	}
	s.order = append(s.order, e.op)
	s.stack = append(s.stack, frame{
		ways: []way{{state: next, key: key, used: w.used}}, next: s.head.next,
		entry: e, order: length,
	})
}

// pop takes back the last known operation and the options before it.
func (s *search) pop() {
	f := s.stack[len(s.stack)-1]
	s.stack = s.stack[:len(s.stack)-1]
	s.order = s.order[:f.order]
	s.left++
	f.entry.ret.relink()
	f.entry.relink()
	s.unmark(f.entry.index)
}

// expand adds the ways that use one more option than the current one. An option
// must have been invoked before position limit. It returns false if the budget
// runs out.
func (s *search) expand(f *frame, limit int) bool {
	w := f.ways[f.at]
	for i, o := range s.options {
		if o.op.Invoke.Pos > limit {
			break
		}
		if w.used.has(i) || o.twin >= 0 && !w.used.has(o.twin) {
			continue // the twin does the same and was there first
		}
		if !s.step() {
			return false
		}
		next, ok := w.state.Step(o.op.Call, nil)
		if !ok {
			continue
		}
		key := next.Key()
		used := slices.Clone(w.used)
		used.set(i)
		if s.remember(key, used) { // never if the state is the same as before
			f.ways = append(f.ways, way{next, key, used, append(slices.Clip(w.path), i)})
		}
	}
	return true
}

func (s *search) mark(index int) {
	s.known.set(index)
	s.done++
	for s.base < len(s.known) && s.known[s.base] == math.MaxUint64 {
		s.base++
	}
}

func (s *search) unmark(index int) {
	s.known.clear(index)
	s.done--
	s.base = min(s.base, index/64)
}

// remember records the known operations in order together with a state and the
// options used, which it keeps. It reports false if there is nothing to gain from
// here, because the search has been in the same place with the same options to
// spare, or more.
func (s *search) remember(stateKey string, used bitset) bool {
	// Known operations are numbered in the order of their invocation, so the set
	// is full up to a point and empty soon after it. Only the part between is
	// written, or long histories would take quadratic memory.
	b := binary.AppendUvarint(s.buf[:0], uint64(s.base))
	for i, rest := s.base, s.done-64*s.base; rest > 0; i++ {
		b = binary.LittleEndian.AppendUint64(b, s.known[i])
		rest -= bits.OnesCount64(s.known[i])
	}
	b = append(b, stateKey...)
	s.buf = b

	sets, found := s.seen[string(b)]
	for _, set := range sets {
		if set.within(used) {
			return false
		}
	}
	if found {
		sets = slices.DeleteFunc(sets, func(set bitset) bool { return used.within(set) })
	}
	s.seen[string(b)] = append(sets, used)
	return true
}

// bitset is a set of small numbers. Its size is fixed.
type bitset []uint64

func newBitset(n int) bitset { return make(bitset, (n+63)/64) }

func (b bitset) has(i int) bool { return b[i/64]&(1<<(i%64)) != 0 }
func (b bitset) set(i int)      { b[i/64] |= 1 << (i % 64) }
func (b bitset) clear(i int)    { b[i/64] &^= 1 << (i % 64) }

// within reports whether b is a subset of other, which has the same size.
func (b bitset) within(other bitset) bool {
	for i, w := range b {
		if w&^other[i] != 0 {
			return false
		}
	}
	return true
}
