# deterministic-sim-tester

[![ci](https://github.com/mananbatraa/deterministic-sim-tester/actions/workflows/ci.yml/badge.svg)](https://github.com/mananbatraa/deterministic-sim-tester/actions/workflows/ci.yml)

**Deterministic simulation testing for distributed systems, in Go.** Run a
whole cluster inside one process with simulated time, network and disk, all
driven by a single seed. Inject partitions, clock skew, dropped and reordered
packets, torn writes and crashes. Replay any failure exactly from its seed,
shrink it to the smallest set of faults that still breaks the system, check
the client history for linearizability, and play the failing run back in a
web viewer.

> Status: under active construction (Dec 21-26 2026). See
> [PROGRESS.md](PROGRESS.md) for the build plan and
> [docs/DESIGN.md](docs/DESIGN.md) for the architecture.

## The core trick

Real Go services use goroutines, timers and `time.Now`, which makes them
nondeterministic. `dst` compiles them to WebAssembly (`GOOS=wasip1`) and runs
them under [wazero](https://wazero.io) with a virtual clock: Go on wasm is
single threaded, randomness comes from the seed, and when every goroutine is
blocked the host jumps the clock straight to the next timer.

The first spike (`internal/spike`) already shows it: a guest with racing
goroutines, random sleeps, map iteration and a 10 s timer prints the same
output for the same seed on every run, and 10.7 s of virtual time pass in
about 0.1 s of wall time.

## License

MIT
