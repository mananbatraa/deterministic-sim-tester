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

## What works today

The native engine runs protocols written against a small actor API. This is a
whole simulation (a tested example in
[`sim/example_test.go`](sim/example_test.go)):

```go
s, err := sim.New(sim.Config{Seed: 42})
// ...
s.AddNode("echo", func(sim.NodeID) sim.Node { return echo{} })
s.AddNode("caller", func(sim.NodeID) sim.Node { return &caller{} })
s.At(90*time.Minute, "crash", func() { s.Crash(0) })
s.At(95*time.Minute, "restart", func() { s.Restart(0) })
res := s.Run() // hours of virtual time, almost no real time
fmt.Println(res.Reason, res.Hash, res.Failure)
```

- Virtual time that jumps from event to event, with a total order on events.
- Crash (power failure), kill (the process only), restart, pause and resume;
  timers and memory die with a node, stable storage survives.
- A simulated network, simulated disks and per-node clocks, described below.
- A SHA-256 hash of the whole execution. `sim.CheckDeterminism` runs a setup
  twice and shows the first event that differs.
- Failures for panics, broken assertions and invariants, livelocks, and
  messages that change after they were sent.

### Simulated network

[`sim/net`](sim/net) models each direction of each link: latency with jitter
and a tail, random and bursty loss, duplication, reordering, bandwidth and
queues. Partitions and other faults are added and removed during the run and can
overlap:

```go
network, err := net.New(net.Config{Default: net.LAN()}) // or WAN, Hostile, your own
s, err := sim.New(sim.Config{Seed: 42, Network: network})
// ... add nodes 0 to 4 ...
n, _ := net.Of(s)
s.At(10*time.Second, "partition", func() {
	// Node 2 still sees everyone; the two sides see only their own and node 2.
	id, err := n.Inject(net.Cut("bridge", net.Bridge([]sim.NodeID{0, 1}, 2, []sim.NodeID{3, 4})))
	// ...
	s.At(20*time.Second, "heal", func() { n.Clear(id) })
})
```

Each packet's luck depends only on the seed, its link and its position on that
link, so removing one fault leaves the luck of every other packet alone.

### Simulated disks

[`sim/disk`](sim/disk) gives every node a small file system that keeps only the
promises a real one makes. Writes land in a page cache; `Sync` makes a file's
content durable, `SyncDir` the names. After a power failure every unsynced
sector is in any of the states it went through, independently of the others, so
writes tear and reorder. Faults add failed syncs (after which the data is gone
although reads still show it, as on Linux), I/O errors, a full disk, bit flips,
slow disks, and disks that lie about syncing.

```go
ctx.Disk().Append("log", record)
ctx.Disk().Sync("log", func(ctx sim.Context, err error) {
	// Only now, and only if err is nil, is the record safe.
})
```

[`targets/wal`](targets/wal/wal.go) puts it to work: a write-ahead log that
survives all of this over 1000 seeds, and six versions of it with one mistake
each, such as acknowledging before the sync, forgetting to sync the directory, or
retrying a failed sync the way PostgreSQL did until 2018. The simulator finds a
run that loses data for every one of them; depending on the bug, 11% to 88% of the
seeds do.

### Simulated clocks

[`sim/clock`](sim/clock) gives every node a monotonic clock that drifts and a wall
clock that is also off and can jump. Timers follow the node's own clock and
move when its speed changes, so a lease can outlive its deadline because the
holder's clock is slow.

[`targets/pingpong`](targets/pingpong/pingpong.go) is the tutorial protocol:
exactly-once pings through loss, duplication, crashes and partitions, checked
over 300 seeds each on a simple and on a hostile network.

In the token-ring benchmark the engine handles about 2 million events per
second on one core of a cloud VM (`go test -bench . ./sim`).

The same seed gives the same hash on amd64, arm64 and 32-bit x86; CI checks all
three.

Still to come: fault plans, the linearizability checker, the CLI, the shrinker, the WebAssembly engine for
real services, and the viewer.

## Running real Go services

Real Go services use goroutines, timers and `time.Now`, which makes them
nondeterministic. The second engine will compile them to WebAssembly (`GOOS=wasip1`) and run
them under [wazero](https://wazero.io) with a virtual clock: Go on wasm is
single threaded, randomness comes from the seed, and when every goroutine is
blocked the host jumps the clock straight to the next timer.

The first spike (`internal/spike`) already shows it: a guest with racing
goroutines, random sleeps, map iteration and a 10 s timer prints the same
output for the same seed on every run, and 10.7 s of virtual time pass in
about 0.1 s of wall time.

## License

MIT
