// Package guest is linked into programs that run inside of a simulation (see
// package wasm). An ordinary program needs nothing of it. It is for programs that want to
// talk to the harness: to report a broken assertion, to use what the harness offers,
// and to receive what it sends.
//
// The functions exist only for GOOS=wasip1.
package guest
