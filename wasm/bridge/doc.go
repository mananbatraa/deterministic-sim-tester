// Package bridge connects the programs of package wasm with the rest of the simulation.
//
//   - [Connections] gives them TCP connections with each other, over the simulated
//     network. The program has them as net.Listener and net.Conn, from guest.Listen and
//     guest.Dial, so that net/http and everything else that takes those runs unchanged.
//     The addresses are the names of the nodes.
//   - [Workload] lets a program be a client of the system under test: it writes down
//     what it asks for and what it is told in a history of package history, and asks a
//     [target.Gate] before every operation.
//
// Both are extensions for [wasm.Config].
package bridge
