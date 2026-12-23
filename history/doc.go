// Package history records what the clients of a system asked for and what they
// were told, for a checker to judge.
//
// A [History] is a list of operations ([Op]). Each has a [Call], the moment it
// was invoked, and one of three outcomes, as in Jepsen:
//
//   - [OK]: the system answered, and [Op.Reply] is the answer.
//   - [Fail]: the operation certainly had no effect and never will.
//   - [Info]: nobody knows. The operation may have taken effect, may do so at any
//     later time, or never will. Every timeout is of this kind.
//
// Calling a timeout a failure is the classic mistake in a test harness: a write
// that timed out may still be on its way.
//
// A [Recorder] builds a history while a simulation runs. The order of events
// is exact, not only as good as a clock: the engine runs one event at a time, and
// the recorder numbers what it is told in that order ([Moment.Pos]).
package history
