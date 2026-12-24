// Command pool is an ordinary Go program: goroutines that share a small pool of
// connections, with timeouts, slow and failing dials, and broken connections. It knows
// nothing of the simulator and also runs on its own:
//
//	go run ./guests/pool -for 5s
//
// It panics when the pool opens too many connections, hands one to two users, loses
// some of its capacity, or lets somebody wait although there is room.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"sync"
	"time"
)

const (
	limit   = 2
	workers = 5
)

func main() {
	bug := flag.String("bug", "", "planted mistake")
	length := flag.Duration("for", 5*time.Second, "how long to work")
	flag.Parse()
	r := run(*bug, *length)
	if r.problem != "" {
		panic(r.problem)
	}
	fmt.Printf("done: %d connections used, %d timeouts, %d refused\n", r.used, r.timeouts, r.refused)
}

// result is what happened in a run.
type result struct {
	used, timeouts, refused int
	problem                 string // the first thing that went wrong
}

// ms returns a random duration of up to n milliseconds, in steps of a tenth. Durations are
// round in real programs, too, which is why things happen in the same instant.
func ms(n int) time.Duration { return time.Duration(rand.IntN(10*n+1)) * time.Millisecond / 10 }

func run(bug string, length time.Duration) result {
	var mu sync.Mutex
	var res result
	inUse := map[int]bool{}
	fail := func(format string, args ...any) { // with mu held
		if res.problem == "" {
			res.problem = fmt.Sprintf(format, args...)
		}
	}
	srv := &server{
		limit: limit, live: map[int]bool{},
		delay:  func() time.Duration { return 1*time.Millisecond + ms(4) },
		refuse: func() bool { return rand.IntN(10) == 0 },
		overflow: func(n int) {
			mu.Lock()
			defer mu.Unlock()
			fail("%d connections are open, but the limit is %d", n, limit)
		},
	}
	pool := NewPool(limit, srv.dial, bug)

	use := func(timeout time.Duration) {
		ctx, cancel := context.WithTimeout(context.Background(), timeout)
		defer cancel()
		c, err := pool.Get(ctx)
		mu.Lock()
		switch {
		case errors.Is(err, errRefused):
			res.refused++
		case err != nil:
			res.timeouts++
		default:
			res.used++
			if inUse[c.ID] {
				fail("connection %d has two users", c.ID)
			}
			inUse[c.ID] = true
		}
		mu.Unlock()
		if err != nil {
			return
		}
		time.Sleep(ms(20))
		mu.Lock()
		delete(inUse, c.ID)
		mu.Unlock()
		if rand.IntN(20) == 0 {
			srv.hangUp(c)
			pool.Discard(c)
			return
		}
		pool.Put(c)
	}

	start := time.Now()
	var wg sync.WaitGroup
	for range workers {
		wg.Go(func() {
			for time.Since(start) < length {
				time.Sleep(ms(60))
				use(5*time.Millisecond + ms(20))
			}
		})
	}
	wg.Wait()

	// Nobody uses the pool any more, so all of it must be there.
	var held []*Conn
	deadline := time.Now().Add(time.Minute)
	for len(held) < limit && time.Now().Before(deadline) {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		c, err := pool.Get(ctx)
		cancel()
		if err == nil {
			held = append(held, c)
		} else if !errors.Is(err, errRefused) {
			break
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(held) < limit {
		fail("the pool has lost %d of its %d connections", limit-len(held), limit)
	}
	if n := pool.Starved(); n > 0 {
		fail("%d callers gave up although the pool had room", n)
	}
	return res
}
