// Package guest is linked into programs that run inside of a simulation (see
// package wasm). An ordinary program needs nothing of it: time, randomness, output and files
// work through the standard library. It is for programs that want
//
//   - connections to other nodes: [Listen] and [Dial] return a net.Listener and a
//     net.Conn. The functions of package net itself do not leave the program;
//   - to be a client whose operations are checked: [Begin] and [Pause];
//   - to report a broken assertion: [Failf];
//   - to offer rare paths to the fault plan: [Buggify];
//   - anything else that the harness offers: [Call] and [Recv].
//
// The functions exist only for GOOS=wasip1.
package guest
