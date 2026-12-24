package tcp

import (
	"errors"
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/model"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// Reasons why a connection fails.
var (
	// ErrRefused: nobody listens on the port.
	ErrRefused = errors.New("connection refused")
	// ErrReset: the other side does not know the connection, or not any more.
	ErrReset = errors.New("connection reset by peer")
	// ErrTimeout: the other side has not answered for too long.
	ErrTimeout = errors.New("connection timed out")
)

// Errors of calls.
var (
	// ErrClosed: there is no such connection or listener, or not any more, or its
	// sending side is closed.
	ErrClosed = errors.New("tcp: use of a closed connection")
	// ErrPortInUse: somebody else listens on the port.
	ErrPortInUse = errors.New("tcp: address already in use")
)

// Config describes the TCP implementation of a node. The zero value has defaults
// like those of a server on Linux, except that it gives up sooner.
type Config struct {
	// SegmentSize is how much data a packet carries at most. Zero means 1460.
	SegmentSize int
	// Buffer is how much data each direction of a connection holds: as much can be
	// written without anybody reading. Zero means 64 KiB.
	Buffer int
	// Retransmit is when a packet is sent again for the first time. The time
	// doubles with every attempt, up to MaxRetransmit. Zero means 200 ms.
	Retransmit time.Duration
	// MaxRetransmit is the longest time between two attempts. Zero means 3 s.
	MaxRetransmit time.Duration
	// Timeout is how long to go on if nothing gets through. Zero means 30 s.
	Timeout time.Duration
	// KeepAlive is how long a connection may be silent before the other side is
	// asked whether it is still there. Zero means 15 s.
	KeepAlive time.Duration
	// Linger is how long a closed connection is remembered, to confirm the end of
	// the other direction once more if that gets lost. Zero means 1 s.
	Linger time.Duration
	// Loopback is how long a segment takes from a node to itself, which does not use the
	// network. Without it, a program that sends to itself until some time has passed would
	// never get there. Zero means 20 µs.
	Loopback time.Duration
}

func (c *Config) complete() error {
	err := errors.Join(
		model.NotNegative("SegmentSize", int64(c.SegmentSize)),
		model.NotNegative("Buffer", int64(c.Buffer)),
		model.NotNegative("Retransmit", c.Retransmit),
		model.NotNegative("MaxRetransmit", c.MaxRetransmit),
		model.NotNegative("Timeout", c.Timeout),
		model.NotNegative("KeepAlive", c.KeepAlive),
		model.NotNegative("Linger", c.Linger),
		model.NotNegative("Loopback", c.Loopback),
	)
	if err != nil {
		return fmt.Errorf("tcp: %w", err)
	}
	set(&c.SegmentSize, 1460)
	set(&c.Buffer, 64<<10)
	set(&c.Retransmit, 200*time.Millisecond)
	set(&c.MaxRetransmit, max(c.Retransmit, 3*time.Second))
	set(&c.Timeout, 30*time.Second)
	set(&c.KeepAlive, 15*time.Second)
	set(&c.Linger, time.Second)
	set(&c.Loopback, 20*time.Microsecond)
	return nil
}

func set[T comparable](field *T, value T) {
	var zero T
	if *field == zero {
		*field = value
	}
}

// Kind says what a segment is for.
type Kind uint8

// Kinds of segments.
const (
	// Syn asks for a connection.
	Syn Kind = iota + 1
	// SynAck accepts one.
	SynAck
	// Data carries bytes, the end of the stream, or only an acknowledgement.
	Data
	// Reset says that the sender does not know the connection.
	Reset
)

// Segment is a packet of a connection.
type Segment struct {
	// Kind says what it is for.
	Kind Kind
	// ToDialer is the direction: whether the receiver is the side that began the
	// connection.
	ToDialer bool
	// Dialer and Acceptor are random numbers that the two sides gave to the
	// connection. Acceptor is zero as long as the sender does not know it.
	Dialer, Acceptor uint64
	// From and To are the ports. They only matter in a Syn.
	From, To uint16
	// Seq is the position of Payload in the stream.
	Seq uint64
	// Ack is the position up to which the sender has everything.
	Ack uint64
	// Window is how many bytes from Ack on the sender has room for.
	Window int
	// Fin says that the stream ends after Payload.
	Fin bool
	// Probe asks for an acknowledgement although there is nothing new.
	Probe bool
	// Payload is the data.
	Payload []byte
}

// Handle names a connection or a listener of a [Stack]. Handles are never used again.
type Handle uint32

// EventKind says what an [Event] is about.
type EventKind uint8

// Kinds of events.
const (
	// Opened: a connection that this side began is ready.
	Opened EventKind = iota + 1
	// Accepted: a listener has a new connection.
	Accepted
	// Received: data has arrived. It takes up room until [Stack.Consumed].
	Received
	// Ended: the other side sends nothing more.
	Ended
	// Writable: there is room again after a Write that did not take everything.
	Writable
	// Failed: the connection is broken, and its handle is no longer valid.
	Failed
)

// Event is something that happened to a connection.
type Event struct {
	// Kind says what happened.
	Kind EventKind
	// Conn is the connection.
	Conn Handle
	// Listener is the listener of a connection that was Accepted.
	Listener Handle
	// Peer and Port are the other side of a connection that was Accepted.
	Peer sim.NodeID
	Port uint16
	// Data is what was Received. It must not be changed.
	Data []byte
	// Err is why the connection Failed.
	Err error
}
