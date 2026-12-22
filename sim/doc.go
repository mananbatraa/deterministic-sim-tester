// Package sim is the native simulation engine: a whole cluster of nodes, and
// the time and network between them, on a single thread driven by one seed.
//
// Protocols implement [Node] and act on the world only through the [Context]
// they are handed. The engine owns the event loop. Everything that will
// happen (a message arriving, a timer firing, a node rebooting, a scheduled
// fault) is an entry in one queue ordered by virtual time and then by
// insertion order. Handling an event takes no virtual time; between events the
// clock jumps, so an idle minute costs nothing.
//
// A run is a pure function of its [Config] and the code under test. The
// engine folds every event into a hash, [Sim.Hash], and [CheckDeterminism]
// compares two runs to catch code that leaks outside nondeterminism (map
// iteration, the real clock, goroutines) into the simulation.
//
// # Mistakes the engine detects
//
// The engine never panics on misuse. It ends the run with a [Failure] when a
// node panics, reports a broken assertion, changes a message after sending
// it, keeps a Context beyond its callback, or spins without letting time
// advance.
package sim
