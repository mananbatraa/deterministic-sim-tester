package shrink

// ddmin returns a small part of items that is still good, in the same order. It
// is the algorithm of Zeller and Hildebrandt: try to do with one of n parts, then
// to do without one of n parts, and if neither works cut the parts in half.
//
// try is given candidates, the smallest first, and returns the index of the first
// that is good, or -1. The items themselves are taken to be good. When ddmin is
// finished, try has refused every candidate that lacks exactly one of the items
// that are left.
func ddmin[T any](items []T, try func([][]T) int) []T {
	if len(items) == 0 || try([][]T{nil}) == 0 {
		return nil
	}
	n := 2
	for len(items) > 1 {
		n = min(n, len(items))
		var cands [][]T
		part := func(i int) (lo, hi int) { return i * len(items) / n, (i + 1) * len(items) / n }
		for i := range n {
			lo, hi := part(i)
			cands = append(cands, items[lo:hi:hi])
		}
		if n > 2 { // with two parts, one is what remains without the other
			for i := range n {
				lo, hi := part(i)
				rest := append(append(make([]T, 0, len(items)), items[:lo]...), items[hi:]...)
				cands = append(cands, rest)
			}
		}
		switch i := try(cands); {
		case i >= n:
			items, n = cands[i], max(n-1, 2)
		case i >= 0:
			items, n = cands[i], 2
		case n == len(items):
			return items
		default:
			n *= 2
		}
	}
	return items
}
