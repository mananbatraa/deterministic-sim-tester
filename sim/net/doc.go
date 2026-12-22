// Package net is a simulated packet network for the native engine: latency
// with jitter and a tail, random and bursty loss, duplication, reordering,
// limited bandwidth with queues, and partitions of any shape.
//
// Every directed link (from one node to another) has its own settings, state
// and random stream. [Config] fixes the network's normal behaviour. During the
// run, [Network.Inject] adds a [Fault] on top and [Network.Clear] takes it
// away again. Faults overlap freely: a link that two partitions cut stays cut
// until both are cleared.
//
// # Independence
//
// Each packet uses up the same number of random values on its link, whatever
// happens to it. The luck of the k-th packet on a link therefore depends on
// the seed, the link and k alone. Traffic on one link never disturbs another,
// and removing a fault leaves the luck of all other packets as it was. That is
// what makes a failing fault schedule worth shrinking: taking one fault out
// does not turn the rest of the run into a different one.
package net
