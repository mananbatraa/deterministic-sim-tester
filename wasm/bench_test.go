package wasm_test

import (
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/wasm"
)

// A whole life of a small program, which bounds how fast a sweep can be.
func BenchmarkInstance(b *testing.B) {
	module(b)
	for b.Loop() {
		w := start(b, sim.Config{}, wasm.Config{}, "hello")
		w.Run()
		w.Close()
	}
}

// Going to sleep and waking up again, with a line of output.
func BenchmarkSleep(b *testing.B) {
	w := start(b, sim.Config{MaxTime: 1 << 62}, wasm.Config{}, "forever")
	b.ResetTimer()
	w.RunFor(time.Duration(b.N) * time.Second)
}
