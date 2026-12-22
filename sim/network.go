package sim

import (
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// Packet is a message handed to the network.
type Packet struct {
	// ID identifies the send; every delivered copy carries the same ID.
	ID uint64
	// SentAt is the virtual time of the send.
	SentAt time.Duration
	// From and To are the endpoints. They always differ.
	From, To NodeID
	// Msg is the payload. The network must not modify it.
	Msg Message
	// Size is the length in bytes of the message's canonical encoding, a
	// stand-in for its size on the wire.
	Size int
}

// Network decides the fate of every packet between two different nodes.
type Network interface {
	// Route appends to buf the delay of each copy to deliver and returns the
	// result: no delay loses the packet, one delivers it, several duplicate
	// it. Negative delays count as zero. When the packet is lost, reason says
	// why, for the trace.
	Route(p Packet, buf []time.Duration) (delays []time.Duration, reason string)
}

// Admitter is an optional interface of a Network that decides again when a
// packet arrives, for example because the cable was cut while it was on its
// way. The engine asks once per copy, before it looks at whether the receiver
// is up or paused.
type Admitter interface {
	// Admit reports whether p reaches its destination. If not, reason says
	// why, for the trace.
	Admit(p Packet) (ok bool, reason string)
}

// Attacher is an optional interface of a Network, a [Clock] or [Disks] that
// needs the simulation it belongs to, for example to trace the faults it injects.
type Attacher interface {
	// Attach is called once, before New returns.
	Attach(s *Sim)
}

// NetworkFactory builds a run's network around its own random stream.
type NetworkFactory func(r *rng.Rand) Network

// Default latency bounds of a run without an explicit network.
const (
	DefaultMinLatency = 1 * time.Millisecond
	DefaultMaxLatency = 10 * time.Millisecond
)

// UniformLatency returns a reliable network whose packets each take a
// uniformly random time in [lo, hi]. Packets can overtake each other.
func UniformLatency(lo, hi time.Duration) NetworkFactory {
	return func(r *rng.Rand) Network { return &uniformNetwork{r: r, lo: lo, hi: hi} }
}

type uniformNetwork struct {
	r      *rng.Rand
	lo, hi time.Duration
}

func (n *uniformNetwork) Route(_ Packet, buf []time.Duration) ([]time.Duration, string) {
	return append(buf, n.r.Duration(n.lo, n.hi)), ""
}
