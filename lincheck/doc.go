// Package lincheck decides whether a history is linearizable: whether every
// operation could have taken effect at one instant between its invocation and its
// return, so that the system behaved like a single copy that does one thing at a
// time.
//
// A [Model] says what that single copy does. [Register], [KV], [Queue] and
// [Lock] are ready to use.
//
// # Algorithm
//
// The search is that of Wing and Gong with Lowe's memoization: put operations
// in order one by one, never one that was invoked after the return of another that
// is still missing, and remember every combination of operations done and state
// reached, because the way there does not matter. Deciding linearizability is
// NP-complete, so two things keep the search small. Objects with different keys
// are checked on their own (Herlihy and Wing proved that this is enough). And
// operations with an unknown outcome, each of which may take effect at any later
// time or never and so doubles the work in the worst case, are used only when
// they matter:
//
//   - only when no known operation leads on, and then as few as possible;
//   - never before an equal one that was invoked earlier;
//   - never if the search has done the same known operations and reached the same
//     state with a part of the same unknown ones. So an unknown operation that
//     would not change the state is never used at all.
//
// The search still has a budget ([Options.MaxSteps]), counted in steps and not
// in seconds, so that the verdict is the same on every machine. When it runs out,
// the verdict is [Unknown].
package lincheck
