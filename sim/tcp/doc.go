// Package tcp gives nodes reliable streams of bytes over a network that loses,
// repeats and reorders packets, with the guarantees of TCP and no others:
//
//   - The bytes of one direction arrive in order, once, and unchanged, or not at all.
//     They may arrive in other pieces than they were sent in.
//   - A successful Write says only that the data is on its way. When a connection
//     breaks, nobody can tell how much of what was sent has arrived.
//   - A node that crashes says nothing. Its peers find out when it is back and does not
//     know the connection any more (a reset), or after a timeout.
//
// A [Stack] is the part of an operating system that does this. A node owns one per
// incarnation and passes on to it the messages and timers that belong to it. What
// happens to the connections comes back as a list of [Event] values and not in
// callbacks, so that nothing runs in the middle of anything else.
//
// The protocol is a small TCP: a handshake of three packets, cumulative
// acknowledgements, a window for flow control, retransmission after a timeout that
// doubles or after three duplicate acknowledgements, reassembly, half-closed
// connections, keep-alive probes. There is no congestion control, as sim/net has no queues
// that other traffic could fill. Random connection numbers do what the initial sequence
// numbers of TCP do: packets of an earlier connection are never taken for those of a later one.
package tcp
