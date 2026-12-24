// Package wire has what package guest, inside of a simulated program, and package bridge,
// outside of it, have to agree on: the names of the host calls and the frames of the inbox.
// All numbers are little endian.
package wire

import "encoding/binary"

// Host calls for connections. A request is a list of 32-bit numbers, and then data. An answer
// begins with the number of an error of WASI, or 0.
const (
	// Listen takes a port and returns a handle and the port.
	Listen = "tcp.listen"
	// Unlisten takes the handle of a listener.
	Unlisten = "tcp.unlisten"
	// Dial takes a port and the name of a node, and returns a handle and the local port.
	Dial = "tcp.dial"
	// Write takes a handle and data, and returns how much of it was taken.
	Write = "tcp.write"
	// Consumed takes a handle and a number of bytes.
	Consumed = "tcp.consumed"
	// CloseWrite and Close take a handle.
	CloseWrite = "tcp.close-write"
	Close      = "tcp.close"
	// Hostname returns the name of the node.
	Hostname = "net.hostname"
)

// Host calls for the workload.
const (
	// Begin takes a call as JSON and returns a [target.Turn] and the ID of the operation.
	Begin = "client.begin"
	// Wait returns for how many nanoseconds to wait before the next operation, as 64 bits.
	Wait = "client.wait"
	// OK takes an ID and a reply as JSON.
	OK = "client.ok"
	// Fail and Info take an ID and a note.
	Fail = "client.fail"
	Info = "client.info"
)

// Frames about connections: one byte for the kind, the handle, and then
const (
	Opened   = iota + 1 // nothing
	Accepted            // the handle of the listener, the port and the name of the peer
	Received            // data
	Ended               // nothing
	Writable            // nothing
	Failed              // the number of an error
)

// Errors of WASI.
const (
	AddrInUse    = 3
	BadHandle    = 8
	ConnRefused  = 14
	ConnReset    = 15
	NoSuchHost   = 23
	ConnTimedOut = 73
)

// Numbers appends 32-bit numbers to buf.
func Numbers(buf []byte, values ...uint32) []byte {
	for _, v := range values {
		buf = binary.LittleEndian.AppendUint32(buf, v)
	}
	return buf
}

// Cut takes n numbers from the front of b. It reports false if b is too short.
func Cut(b []byte, n int) (values []uint32, rest []byte, ok bool) {
	if len(b) < 4*n {
		return nil, nil, false
	}
	for i := range n {
		values = append(values, binary.LittleEndian.Uint32(b[4*i:]))
	}
	return values, b[4*n:], true
}
