// Package slow says whether tests run in an environment in which programs for the wasm engine
// are many times slower. Tests that need minutes there do less, and run in full elsewhere.
package slow

import "strconv"

// Guests reports that programs run slowly: the race detector slows down their host calls and their compilation,
// and on processors with 32 bits wazero has only an interpreter.
const Guests = race || strconv.IntSize == 32
