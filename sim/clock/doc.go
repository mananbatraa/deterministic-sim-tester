// Package clock gives every simulated node its own, imperfect clocks.
//
// A node has a monotonic clock ([sim.Context.Now]), which drives its timers,
// and a wall clock ([sim.Context.Wall]). Both advance at the node's own rate,
// which is off by its drift. The wall clock is wrong by an offset as well, and
// a [Fault] can make it jump; the monotonic clock never jumps and never goes
// back, as on Linux.
//
// [Config] describes ordinary clocks: every node draws an offset and a drift
// within the given bounds. A [Fault] is added with [Clocks.Inject] and removed
// with [Clocks.Clear]. When the speed of a clock changes, timers that are
// already armed go off earlier or later accordingly.
//
// All arithmetic is exact in integers, so a run replays the same on every
// platform. Offset and drift of a node come from a random stream of its own:
// they depend on the seed and the node's ID alone.
package clock
