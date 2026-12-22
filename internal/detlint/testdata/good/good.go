// Package good stays within the rules.
package good

import "time"

func good(m map[string]int, xs []int) (n int, d time.Duration) {
	for range xs {
		n++
	}
	for range 3 {
		n++
	}
	for _, v := range m { //dst:allow addition is commutative
		n += v
	}
	return n, 3 * time.Second
}

type clock struct{}

// Now shares a name with time.Now but is harmless.
func (clock) Now() int { return 0 }

func use() int { return clock{}.Now() }

var _ = use
var _ = good
