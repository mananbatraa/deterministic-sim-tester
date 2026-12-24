// Package wasm runs ordinary Go programs inside of a simulation.
//
// The program is compiled with GOOS=wasip1 GOARCH=wasm and executed by wazero.
// It keeps its goroutines, channels, timers and maps, but everything that it can
// learn about the world comes from the host, and the host is the simulation:
//
//   - Clocks. time.Now and the monotonic clock read the simulated clocks of the
//     node. They stand still while the program computes.
//   - Sleeping. When every goroutine is blocked, the Go runtime calls
//     poll_oneoff to sleep until its next timer. The engine then suspends the whole
//     program, goes on with the rest of the simulation, and continues the program when
//     the timer of the node goes off or a message comes in.
//   - Randomness. random_get draws from the node's stream. The Go runtime also
//     seeds the order of maps, the choices of select and math/rand from it.
//   - Output. Every line that is printed becomes a log event of the trace.
//   - Files. Package os works on the simulated disk of the node (see [Config.Dir]). A
//     sync takes as long as the disk needs, and a crash loses what was not synced.
//   - Everything else has to go through a host call that the harness offers (see
//     [Config.Calls] and [Extension]), or it ends the run with a clear message. Nothing of
//     the real machine is visible.
//
// Go on wasm has a single thread and no preemption, so the same input leads to the
// same schedule. It also means that goroutines only take turns where they block:
// races that need two goroutines at the same instant are for the race
// detector, while races in the order of timers, messages, timeouts and faults are
// what this engine is for.
//
// A [Guest] is a [sim.Node]. A crash destroys the instance together with everything
// in its memory, a pause delays its timers, and a clock fault changes its time.
// Every node of a cluster is an instance of its own.
//
// # The bridge
//
// A program calls the host with two functions of the module "dst", and hears from
// it on a file descriptor. Package guest wraps both:
//
//	call(name, nameLen, req, reqLen uint32) int64  // length of the answer; ^length if it is an error
//	take(ptr uint32)                               // copies the answer of the last call
//
// File descriptor 3 is the inbox: a stream of frames, each with its length (32 bits,
// little endian) and its [Channel] (one byte) in front. It does not block, so that the Go runtime
// includes it in poll_oneoff. That is what makes "sleep until T or until
// something arrives" work without any change to the runtime.
package wasm
