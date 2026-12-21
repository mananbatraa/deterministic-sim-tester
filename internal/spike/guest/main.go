//go:build wasip1

// Command guest is the wasm determinism spike: goroutines with random sleeps,
// map iteration and a long timer. Under dst's virtual clock it must print
// the same line for the same seed.
package main

import (
	"fmt"
	"math/rand"
	"sync"
	"time"
)

func main() {
	start := time.Now()
	var mu sync.Mutex
	var order []int
	var wg sync.WaitGroup
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			time.Sleep(time.Duration(rand.Intn(1000)) * time.Millisecond)
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
		}(i)
	}
	wg.Wait()
	m := map[int]int{1: 1, 2: 2, 3: 3, 4: 4, 5: 5, 6: 6}
	var ks []int
	for k := range m {
		ks = append(ks, k)
	}
	t := time.NewTimer(10 * time.Second)
	<-t.C
	fmt.Println(order, ks, time.Since(start), rand.Int())
}
