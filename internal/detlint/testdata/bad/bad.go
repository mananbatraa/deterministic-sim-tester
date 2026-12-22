// Package bad breaks every rule once. Each line with a want comment must be
// reported.
package bad

import (
	"maps"
	"math/rand" // want "import of math/rand"
	"reflect"
	"time"
)

type set map[string]bool

func bad(m map[string]int, s set, ch chan int) {
	go func() {}() // want "goroutine"
	select {       // want "select"
	case <-ch:
	default:
	}
	for range m { // want "range over a map"
	}
	for range s { // want "range over a map"
	}
	for range maps.Keys(m) { // want "use of maps.Keys"
	}
	_ = time.Now()  // want "use of time.Now"
	f := time.Sleep // want "use of time.Sleep"
	f(0)
	_ = reflect.ValueOf(m).MapKeys() // want "MapKeys"
	_ = rand.Int()
	for range m { //dst:allow
		// want-above "needs a reason" "range over a map"
	}
}
