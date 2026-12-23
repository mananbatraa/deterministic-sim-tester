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
survives all of this except silent damage over 1000 seeds, and six versions of it with one mistake
each, such as acknowledging before the sync, forgetting to sync the directory, or
retrying a failed sync the way PostgreSQL did until 2018. The simulator finds a
run that loses data for every one of them; depending on the bug, 6% to 81% of the
seeds do.

### Simulated clocks

[`sim/clock`](sim/clock) gives every node a monotonic clock that drifts and a wall
clock that is also off and can jump. Timers follow the node's own clock and
move when its speed changes, so a lease can outlive its deadline because the
holder's clock is slow.

### Fault plans and swarm testing

[`fault`](fault) decides what goes wrong, and when. One call gives every seed its
own mix of partitions, bad links, crashes, pauses, clock and disk faults:

```go
plan, err := fault.Unleash(s, fault.Profile{End: 30 * time.Second, MaxDown: fault.Minority(5)})
```

Each seed uses a random half of the kinds, because runs in which everything
breaks at once hide the bugs that need one thing to break for long enough. At
`End` everything heals, and the system has to recover. A plan is plain data; this
one was written by hand and replays exactly like a generated one:

```json
{
  "heal": "10s",
  "faults": [
    {"at": "50ms", "for": "2s", "crash": [0]},
    {"at": "1s", "for": "3s", "net": {"links": ["n0>n1", "n1>n0"], "block": true}},
    {"at": "2.5s", "clock": {"nodes": [1], "jump": "-5s"}}
  ]
}
```

The code under test can offer its own rare paths, as in FoundationDB:
`if ctx.Buggify("flush early") { ... }` is false in normal runs and sometimes true
under a plan.

[`invariant`](invariant) says what must hold: `Always` after every event,
`Eventually` and `Settles` within a deadline after healing.

```go
checks := invariant.New(s)
var leaders invariant.Fixed[uint64, sim.NodeID] // one leader per term
checks.Always("one leader per term", func() error { return leaders.Observe(term, leader) })
checks.Settles("replicas agree", plan.Heal, time.Minute, func() error { /* ... */ })
```

### Linearizability

[`history`](history) records what clients asked for and what they were told.
[`lincheck`](lincheck) decides whether a system that does one thing at a time could
have given the same answers:

```go
rec := history.NewRecorder(s.Now)
id := rec.Invoke(client, history.Call{Do: history.Write, Key: "x", Value: "1"})
// ... later: rec.OK(id, reply), or rec.Info(id, "timeout") if nobody knows ...
res, err := lincheck.Check(lincheck.Register("0"), rec.History(), lincheck.Options{})
if ce := res.Counterexample(); ce != nil {
	fmt.Print(ce.Explain())
}
```

There are models for registers with compare-and-swap, key-value stores, queues
and locks. A violation comes with evidence: the first reply that nothing can explain,
the longest order that is possible, and what is stuck after it. This one is
from the tested [example](lincheck/example_test.go):

```
register "x" is not linearizable.
No order explains the reply to
  #2 c2 [4ms, 5ms] read(x) = "old"
The longest order that is possible:
  #0 c1 [1ms, ...] write(x, "new") = ?
  #1 c2 [2ms, 3ms] read(x) = "new"
The state is then "new", #2 has to be next, and none of these can be:
  #2 c2 [4ms, 5ms] read(x) = "old"
```

The verdicts agree with [porcupine](https://github.com/anishathalye/porcupine) and with a
brute-force search on tens of thousands of random histories. The checker handles about a
million operations per second when a history is easy, and many timeouts at once,
which is what fault injection produces and what makes the problem hard.

[`targets/register`](targets/register/register.go) uses it: three clients and a
server under generated faults. The correct server passes 300 seeds with 61,000
operations, of which 4,200 timed out. Each planted bug is found: carrying out repeated
requests twice (96% of the seeds), answering before storing (10%), reading from a stale
cache (8%), and forgetting after a crash which requests were done (3%). The fifth is a mistake of the test itself, which
records a timeout as a failure and so blames a correct server.

[`targets/pingpong`](targets/pingpong/pingpong.go) is the tutorial protocol:
exactly-once pings through loss, duplication, crashes and partitions, checked
over 300 seeds on a simple network, and 300 more on a hostile one under generated
faults.

In the token-ring benchmark the engine handles about 2 million events per
second on one core of a cloud VM (`go test -bench . ./sim`).

The same seed gives the same hash on amd64, arm64 and 32-bit x86; CI checks all
three.

Still to come: the CLI, the shrinker, the
WebAssembly engine for real services, and the viewer.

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
