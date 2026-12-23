// Package fault decides what goes wrong in a run, and when.
//
// A [Plan] is a list of timed faults: partitions, slow or lossy links, crashes,
// pauses, clock jumps, failing disks. It is plain data with a JSON form, so a
// failing run can be stored, edited and shrunk, and it replays exactly.
//
// [Generate] draws a plan from a seed. It practises swarm testing: every seed
// gets its own random subset of the kinds of fault and its own intensities,
// because runs in which everything goes wrong at once tend to miss the bugs that
// need one thing to go wrong for long enough. A plan ends with a healing phase,
// after which the system under test must recover.
//
// [Unleash] does both for a run:
//
//	plan, err := fault.Unleash(s, fault.Profile{End: 30 * time.Second})
package fault
