// Package viewer turns a run into a web page that shows what happened: a
// space-time diagram with a lane for every node, messages as lines between them,
// faults as bands, the operations of the clients, and the violation.
//
// The work is split so that most of it can be tested without a browser. A
// [Builder] reduces the trace to a [Model] while the run goes on. [Write] puts
// the model and everything in the folder assets into one HTML file that needs no
// server and no network. In the page, assets/layout.js is plain functions, tested
// with "node --test", and assets/app.js draws and listens.
//
// The page belongs to one run and does not change any more, so the same run always
// gives the same file, except for the addresses in the stack trace of a panic.
package viewer
