# Design: deterministic-sim-tester (`dst`)

`dst` is a deterministic simulation tester for distributed systems written in
Go, in the spirit of FoundationDB's simulator, TigerBeetle's VOPR and
Antithesis, at a scale one person can read end to end.

One 64-bit **seed** fully determines a run: the cluster's message timings,
which packets are lost or reordered, when clocks jump, which disk writes tear,
when nodes crash, and the client workload. A failing seed therefore replays
the exact same execution, byte for byte, as many times as you like, on any
machine.

## Goals

1. **Whole cluster in one process.** Every node, the network between them, their
   disks and their clocks are simulated in a single OS process on a single
   thread of execution. No sockets, no sleeps, no real time.
2. **Bit-for-bit determinism.** Same seed, same binary => same trace hash.
   CI enforces this by running sampled seeds twice and comparing hashes.
3. **Time compression.** Simulated time only advances when every node is
   idle, jumping straight to the next timer. Minutes of cluster time run in
   milliseconds of wall time.
4. **Aggressive, realistic faults.** Partitions (full, asymmetric, bridge),
   drops, duplicates, reordering, latency spikes, clock skew/drift/jumps,
   crashes and restarts, lost unsynced writes, torn writes, bit flips, disk
   full, slow disk.
5. **Minimal reproductions.** A failing run is shrunk to the smallest fault
   schedule and workload that still fails, then replayed and verified.
6. **Correctness oracles.** Linearizability checking of the recorded client
   history, plus per-target invariants (single leader per term, committed
   entries never lost, replicas converge).
7. **Runs real code.** Not just toy protocols written for the simulator: the
   unmodified (or minimally seamed) production code of
   [raft-kv-store](https://github.com/mananbatraa/raft-kv-store) and
   [distributed-cache](https://github.com/mananbatraa/distributed-cache).
8. **Explain failures.** A web viewer plays back any seed as a space-time
   diagram: node lanes, message arrows, fault bands, client operations, and
   the exact operations that broke linearizability.

## The determinism problem in Go

Go is hostile to determinism: the runtime scheduler preempts goroutines on
many OS threads, `select` picks randomly among ready cases, map iteration
order is randomized, and `time.Now` reads the real clock. `dst` offers two
engines that solve this in different ways.

### Engine 1: native actor engine (`sim/`)

Protocols are written against a small actor API. The engine owns the only
event loop:

```
type Node interface {
    Start(ctx Context)                 // boot or reboot after a crash
    Receive(ctx Context, from NodeID, msg Message)
    Timer(ctx Context, id TimerID)
}
```

`Context` exposes `Now()`, `Send()`, `SetTimer()`, `Disk()`, `Rand()` and
`Buggify()`. Every event (message delivery, timer firing, fault, client op)
is an entry in one priority queue ordered by `(virtual time, sequence
number)`, so ties break deterministically. There are no goroutines inside a
simulation, which makes this engine extremely fast (target: >100k events/s
per core) and lets a seed sweep run one simulation per core in parallel.

### Engine 2: WebAssembly engine (`wasm/`) for real Go code

Real services use goroutines, channels, `time.Now`, `time.After` and
`crypto/rand`. Rewriting them as actors is not an option. Instead the target
is compiled with `GOOS=wasip1 GOARCH=wasm` and executed inside
[wazero](https://wazero.io), a pure Go WebAssembly runtime:

- **Scheduling.** Go on wasm is single threaded: the Go runtime multiplexes
  all goroutines onto one thread and only switches at well-defined points.
  Given identical inputs, it makes identical scheduling decisions.
- **Time.** The host supplies the guest's `clock_time_get` (wall and
  monotonic) from a virtual clock. When every goroutine is blocked, the Go
  runtime calls `poll_oneoff` to sleep until its next timer; the host
  intercepts that sleep and simply advances virtual time. This is time
  compression for free.
- **Randomness.** `random_get` is fed from the seeded PRNG, which also
  seeds the runtime's map iteration order and `math/rand`.
- **Network and disk.** The guest links a small SDK (`guest/`) whose
  `net.Listener`/`net.Conn`, transport and storage implementations call into
  the host through `//go:wasmimport` functions. The host's simulated network
  and disk apply faults exactly as in engine 1.

A spike (Dec 21) confirmed the core idea: a guest spawning 5 goroutines with
random sleeps, iterating a map and waiting on a 10 s timer produced the same
output for the same seed every time, different output for a different seed,
and finished 10.7 s of virtual time in ~0.12 s of wall time.

Per-node clock skew is the one thing a single guest cannot express through
`time.Now` (the whole guest shares one clock). Targets that accept an
injectable clock get true per-node skew; others get skew at the network
layer only. Adding a clock seam to raft-kv-store is part of the plan.

## Packages

| Package | Responsibility |
|---|---|
| `sim/rng` | Seeded PRNG (PCG/SplitMix), forkable streams per subsystem so adding a fault type does not perturb the workload stream |
| `sim` | Virtual clock, event queue, actor engine, crash/restart, run loop, budgets (max time, max events) |
| `sim/net` | Simulated network: latency models, loss, duplication, reordering, partitions, bandwidth, per-link state |
| `sim/disk` | Simulated disk: page cache vs durable state, fsync, crash drops unsynced data, torn writes at sector granularity, bit flips, ENOSPC, latency |
| `sim/clock` | Per-node clocks with offset, drift and jumps on top of the global virtual time |
| `fault` | Fault schedule (timed list of fault events), nemesis generators, swarm testing (each seed enables a random subset of fault types), BUGGIFY knobs |
| `history` | Client operation history (invoke/ok/fail/info), models (register, KV, CAS, queue) |
| `lincheck` | Linearizability checker: Wing-Gong-Lowe search with memoization, per-key partitioning (P-compositionality), counterexample extraction; cross-checked against porcupine in tests |
| `invariant` | Online invariant checks evaluated after every event |
| `trace` | Structured trace of every event (JSONL), Lamport clocks, trace hash for determinism checks |
| `shrink` | Delta debugging (ddmin) over fault schedule and workload, plus time compression of the schedule; every candidate is a full deterministic replay |
| `wasm` | wazero host: virtual clock/sleep/rand, host-call bridge for network, disk, history and trace |
| `guest` | SDK linked into wasm targets: simulated `net.Listener`/`net.Conn`, file storage, client workload hooks |
| `targets/toy` | Small protocols with planted bugs (naive replicated register, broken leader election, unsafe lock service) used as test oracles: dst must find each bug |
| `targets/raftkv` | Harness for raft-kv-store (wasm engine) |
| `targets/dcache` | Harness for distributed-cache (wasm engine) |
| `cmd/dst` | CLI: `run`, `sweep`, `replay`, `shrink`, `view`, `bench` |
| `viewer/` | React + TypeScript web viewer for traces |

## Run lifecycle

```mermaid
flowchart LR
  seed[seed] --> rng[rng streams]
  rng --> plan[fault plan + workload]
  plan --> engine{engine}
  engine -->|actors| native[native sim]
  engine -->|real code| wasm[wazero guest]
  native --> trace[trace + history]
  wasm --> trace
  trace --> check[invariants + lincheck]
  check -->|fail| shrink[shrinker]
  shrink --> repro[minimal seed + plan]
  repro --> viewer[web viewer]
```

## Determinism rules (enforced)

- No goroutines, `time`, `math/rand` global or map iteration inside the
  native engine's hot path (a lint test greps for them).
- Every random choice draws from a named stream forked from the seed.
- The trace hash covers every event; `dst run --check-determinism` runs each
  seed twice and fails on any difference. CI runs it on a seed sample.

## Shrinking

A failing run is described by `(seed, fault plan, workload)`. The shrinker
first replays with the plan made explicit (no more randomly generated faults),
then applies ddmin to the list of faults, then to the workload, then tries to
pull every fault earlier in time and shorten durations. Each candidate is a
full deterministic replay; a candidate is kept only if the same oracle fails.
The output is a JSON repro file that `dst replay` and the viewer accept.

## Correctness oracles

- **Linearizability** of client histories with timeouts recorded as
  indeterminate (`info`) operations, as Jepsen does.
- **Target invariants**, for example for Raft: at most one leader per term,
  a committed index never changes its entry, state machines apply the same
  prefix.
- **Liveness under healing**: after all faults heal, the cluster must make
  progress within a bound.

## Non-goals

Simulating CPU time and the kernel; finding bugs in the Go runtime; multi
process targets in languages other than Go.
