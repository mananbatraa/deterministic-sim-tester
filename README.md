# deterministic-sim-tester

[![ci](https://github.com/mananbatraa/deterministic-sim-tester/actions/workflows/ci.yml/badge.svg)](https://github.com/mananbatraa/deterministic-sim-tester/actions/workflows/ci.yml)

**Deterministic simulation testing for distributed systems, in Go.** Run a
whole cluster inside one process with simulated time, network and disk, all
driven by a single seed. Inject partitions, clock skew, dropped and reordered
packets, torn writes and crashes. Replay any failure exactly from its seed,
shrink it to the smallest set of faults that still breaks the system, check
the client history for linearizability, and look at the failing run in a
web page that shows what led to it.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/viewer-violation-dark.png">
  <img alt="Space-time diagram of a failing run: six nodes, messages between them, and a read in red that returns an older value than the read before it" src="docs/images/viewer-violation-light.png">
</picture>

> Status: under active construction (Dec 21-26 2026). See
> [PROGRESS.md](PROGRESS.md) for the build plan and
> [docs/DESIGN.md](docs/DESIGN.md) for the architecture.

## Try it

```
go install github.com/mananbatraa/deterministic-sim-tester/cmd/dst@latest

dst list                                        # systems to test, and their planted bugs
dst sweep abd                                   # 1000 seeds of the correct version
dst sweep abd -bug no-write-back -out repros    # now with a bug
dst replay repros/abd-no-write-back-2.json -v   # the same run again, explained
dst shrink repros/abd-no-write-back-2.json      # the smallest run that fails like it
dst view repros/abd-no-write-back-2.min.json    # a web page that shows it
```

The sweep finds seeds that break the system, and writes down everything that is
needed to repeat the first one:

```
seed 2: FAIL linearizability at 11.946548682s: register "x" is not linearizable: no order explains #109 c3 [11.772459899s, 11.946548682s] read(x) = "4.37"
  wrote repros/abd-no-write-back-2.json
...
abd with bug no-write-back: 1000 seeds, 583 passed, 417 failed, 0 unknown; 6h56m40s of virtual time, 3705370 events
     417  linearizability (first: seed 2)
```

Every seed is a simulation of its own, so a sweep uses all cores, and prints the same
whatever their number. On 4 cores, 10,000 seeds of the correct `abd`, which is 69 hours of cluster time, take
about 13 seconds. New seeds run [every night](.github/workflows/nightly.yml); a failure is shrunk and uploaded with a page that shows it.

| Command | What it does |
|---|---|
| `dst run TARGET -seed N` | one seed; `-v` shows the faults and explains a failure, `-trace` writes every event as JSON Lines, `-history` what the clients saw, `-save` a file for `replay` |
| `dst sweep TARGET -seeds N` | many seeds, with a summary by oracle; `-stop-after`, `-out DIR`, `-shrink`, `-workers` |
| `dst shrink FILE` | turns a failing run into a small one; `-seeds 0` keeps its seed, `-max-runs` limits the search |
| `dst replay FILE` | repeats a run and says whether it is the same execution, the same failure, or neither |
| `dst view FILE` | writes a web page that shows the run in a file for `replay`, or a trace; `-out`, `-timers`, `-history` |
| `dst bench TARGET` | measures seeds and events per second, how much faster than real time it is, and what more cores bring; `-seeds`, `-rounds`, `-workers 1,2,4`, `-json FILE` |

`run` and `replay` also write that page, with `-html`. `run`, `sweep` and `replay` take `-check-determinism` (run everything twice and compare); `run` and `sweep` also take `-plan FILE` (faults
written by hand), `-kinds "crash,packet loss"`, `-no-faults`, and `-ops`, `-from` and `-skip` to run a part of the workload. The exit code is 0
if all passed, 1 if something failed, 3 if nothing failed but a check could not be
decided, which is never counted as a pass.

### What it finds

The systems that come with it are small, apart from the last two, and correct as far as 10,000 seeds each can
tell (4,000 for `wal`, 1,500 for `raftkv`, 700 for `dcache`). Every one except the tutorial also has versions with one mistake, all of which are found
within 1000 seeds:

| Target | Planted bug | Seeds that find it |
|---|---|---|
| [`abd`](targets/abd/abd.go): a register on three replicas without a leader | a read does not write back what it returns | 42% |
| | a quorum of one less than a majority | 100% |
| | the last write wins, by wall clock | 64% |
| | replicas confirm what is only in memory | 26% |
| | two writes of a client can share a tag | 0.4% |
| [`election`](targets/election/election.go): a leader per term, as in Raft | a node forgets its vote in a crash | 1.1% |
| | a vote that arrives twice counts twice | 15% |
| | a late vote for an earlier term counts | 3.7% |
| | a candidate votes for itself and for a rival | 22% |
| [`lease`](targets/lease/lease.go): a file guarded by a lock that expires | no fencing tokens | 20% |
| | the fence learns from writes, but not from reads | 0.2% |
| | the storage forgets the fence in a crash | 0.3% |
| | the lock service hands out tokens again after a crash | 59% |
| [`register`](targets/register/register.go): one server and its clients | four server bugs, one mistake of the test | 3% to over 99% |
| [`wal`](targets/wal/wal.go): a write-ahead log on a bad disk | six storage bugs | 7% to 82% |
| [`pool`](targets/pool/target.go): real Go code, goroutines that share connections | five bugs with timeouts and full pools | 13% to 99% |
| [`httpkv`](targets/httpkv/target.go): a real `net/http` server and its clients | seven bugs with syncs, torn logs, repeated requests and partial reads | 1% to 98% |
| [`raftkv`](targets/raftkv/target.go): [raft-kv-store](https://github.com/mananbatraa/raft-kv-store), a real Raft cluster | six bugs with votes, acknowledgements, leases, stale reads and sessions, and **three that were in it** ([findings](docs/findings.md)) | see below |
| [`dcache`](targets/dcache/target.go): [distributed-cache](https://github.com/mananbatraa/distributed-cache), a real cache with shards and failover | four mistakes of clients and operators, and **two versions from before its bugs were found** ([findings](docs/findings.md)) | see below |

The rare ones are the reason to run many seeds. `shared-tag`, for example, needs a client that gives up on a
write after one replica has it, and then begins another write that does not see that replica.

### Shrinking

A seed that fails has dozens of faults and hundreds of operations, and nearly all of them
are noise. [`shrink`](shrink) removes it: `dst shrink` leaves out faults and operations, and makes
the faults that remain hit fewer nodes and links, do less, and come earlier. After every step it runs the whole simulation
again, and keeps the step only if the same check fails. This is what remains of a run in which a server confirms
writes before it stores them:

```
$ dst shrink repros/register-write-behind-9.json
  before: 9 faults in 9 places, random rare paths, 294 operations
  after:  1 fault in 1 place, 3 operations
  911 runs, nothing can be left out any more
...
faults:
  190ms to the end: crash (n0)
  191ms: heal
...
    #1 c1 [43.236649ms, 72.18275ms] read(x) = "0"
    #0 c3 [18.04504ms, 197.452384ms] cas(x, "0" -> "3.1") = true
  The state is then "3.1", #2 has to be next, and none of these can be:
    #2 c1 [116.77929ms, 305.224389ms] cas(x, "0" -> "1.2") = true
```

One crash in the wrong millisecond, and two clients have both swapped the same value. The first failing seed of every planted
bug, before and after:

| Bug | Faults | Operations |
|---|---|---|
| `abd`: no write-back, small quorum, wall clock | 26, 10, 10 → none | 255, 554, 353 → 5, 2, 4 |
| `abd`: ack before store | 21 → 1 | 248 → 4 |
| `abd`: shared tag | 25 → 8 | 270 → 51 |
| `election`: forget vote | 53 → 2 | |
| `election`: count twice, stale vote, forget own vote | 31, 24, 31 → none (one rare path) | |
| `lease`: no fencing | 58 → none (one rare path) | 70 → 3 |
| `lease`: fence writes, forget fence, forget token | 43, 29, 58 → 1 each | 74, 97, 12 → 5, 11, 2 |
| `register`: write-behind, forget sessions, timeout is failure | 9, 19, 14 → 1 each | 294, 328, 295 → 3, 1, 5 |
| `register`: no dedup, cached reads | 9, 9 → none | 425, 421 → 1, 3 |
| `wal`: no dir sync | 12 → none | 119 → 1 |
| `wal`: ack before sync, retry sync, trust cache, keep partial | 11, 10, 10, 12 → 1 each | 117, 117, 117, 119 → 1, 2, 2, 3 |
| `wal`: no checksum | 11 → 2 | 117 → 1 |

Most of these take less than half a second, `shared-tag` about two. "None" means that the network of the target,
which always loses, repeats and reorders packets, is bad enough. The tests check for each of them that
no fault, place, rare path or operation can be left out, that the correct version passes the same run, and that
the result is the same with any number of cores.

### Looking at a run

`dst view` turns a run into one HTML file that needs no server and loads nothing, so it can be sent to
somebody or kept with a bug report ([`viewer`](viewer/doc.go)). The picture at the top is the smallest run of `abd` without the write-back: bob reads 3.2, and then 3.1.

- Every node has a lane, which shows when it is down or paused, and every message is a line. Lost ones are red and say why.
- Faults are bands above the lanes, with a stripe below each lane that they hit. Click on one to see where it applies.
- Operations of clients are bars. The one whose answer nothing can explain is red, and the panel lists the longest order that is possible.
- **Click on anything, and everything that cannot have influenced it fades.** What is left is its causal past: the events from which a chain of messages leads
  to it. In the picture, the store of 3.2 to replica-2 fades: it arrives after bob has asked that replica.
- A selection can also show its future, which is all that it can have influenced, or both.
- **Play** (or space) runs the whole thing again, up to the violation. The line at the top can also be dragged. What comes later is dim, and dots show where every message is.
- Types of messages can be switched off, so that heartbeats do not hide the votes.
- The wheel zooms, dragging moves, `v` goes back to the violation, and `[` and `]` step through the events. Everything in the diagram is also there as text.
- The address follows what is on the screen, so a link points to a moment and to what is selected.

A violation of an invariant comes with the faults of that moment and the last events before it. Here, a node of `election` forgets its vote in a crash, and term 2 gets two leaders. The run has been played back to 1.08 s:

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/images/viewer-faults-dark.png">
  <img alt="Diagram of an election with fault bands, nodes that are down, lost messages, and a cursor behind which everything is dim" src="docs/images/viewer-faults-light.png">
</picture>

A run of `dcache` with 390,000 events gives a page of half a megabyte, because timers and the steps of guest programs are left out. A page opens on what led to the violation.

A new system is a [`target.Target`](target/target.go): a function that adds nodes, workload
and checks to a run. Seeds, faults, verdicts, files and the command line come for free.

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
- Crash (power failure), kill (the process only), graceful shutdown, restart, pause
  and resume;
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
breaks at once hide the bugs that need one thing to break for long enough. A target
can also ask for graceful shutdowns, one at a time or of the whole cluster in turn. At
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
server under generated faults. The correct server passes 300 seeds with 91,000
operations, of which 4,400 timed out. Each planted bug is found: carrying out repeated
requests twice (over 99% of the seeds), answering before storing (12%), reading from a stale
cache (12%), and forgetting after a crash which requests were done (3%). The fifth is a mistake of the test itself, which
records a timeout as a failure and so blames a correct server.

[`targets/pingpong`](targets/pingpong/pingpong.go) is the tutorial protocol:
exactly-once pings through loss, duplication, crashes and partitions, checked
over 300 seeds on a simple network, and 300 more on a hostile one under generated
faults.

### Speed

`dst bench` runs the same seeds several times, takes the median, and fails if any round does something else than the first. On
a cloud VM with four cores:

| Target | Seeds/s, 1 core | Seeds/s, 4 cores | Events/s, 4 cores | Virtual time per second, 4 cores |
|---|---|---|---|---|
| `pingpong` | 3,900 | 13,900 | 3.4 million | 11 days |
| `lease` | 650 | 2,500 | 4.9 million | 25 hours |
| `register` | 550 | 2,050 | 3.0 million | 14 hours |
| `wal` | 540 | 1,780 | 0.8 million | 7 hours |
| `election` | 370 | 1,410 | 3.5 million | 8 hours |
| `abd` | 200 | 780 | 3.1 million | 5 hours |
| `pool`, a real Go program | 60 | 230 | 0.17 million | 8 hours |
| `httpkv`, four of them | 3.3 | 12 | 22,000 | 98 s |
| `raftkv`, six | 0.6 | 1.9 | 13,000 | 15 s |
| `dcache`, eight | 0.2 | 0.7 | 88,000 | 16 s |

That includes drawing the faults, hashing every event and checking the results. The engine alone handles about 2 million events per
second on one core (`go test -bench . ./sim`). The first benchmark showed that four cores were hardly faster than one for
`wal`: a run needs so little memory that the garbage collector ran hundreds of times per second. Letting it run less often made
sweeps 1.8 to 4.6 times as fast.

The same seed gives the same hash on amd64, arm64 and 32-bit x86; CI checks all
three.

## Running real Go programs

Real Go code uses goroutines, timers and `time.Now`, which makes it nondeterministic. The second
engine ([`wasm`](wasm/doc.go)) compiles a program to WebAssembly (`GOOS=wasip1`) and runs it
under [wazero](https://wazero.io) as a node of the simulation:

- Go on wasm has one thread, and all that the program learns from outside comes from the seed: the clocks, the
  random numbers, and through them the order of maps and the choices of `select`.
- When every goroutine is blocked, the engine suspends the whole program until its next timer or
  message, while the rest of the simulation goes on. An hour of `time.Sleep` takes no time.
- Crashes, pauses and clock faults work as for every other node. A crash destroys the memory of the program.
- A graceful shutdown closes the channel that `guest.Terminated()` returns, in place of the signal that wasm does not have.
- A panic, a deadlock, an exit code, a program that spins, and the use of something that is not simulated are
  all told apart, with the stack trace of the program.

```go
module, err := guests.Load("pool")                 // go build + machine code, both cached
program, err := wasm.New(wasm.Config{Module: module, Args: []string{"pool"}})
s.AddNode("pool", program)
```

[`targets/pool`](targets/pool/target.go) tests [an ordinary Go program](guests/pool) that knows nothing of the simulator:
goroutines that share a pool of connections, with timeouts and failing dials. Each of its five planted
bugs is found within 100 seeds. One of them loses a connection if it is handed over in the very instant in
which the waiter gives up:

```
$ dst sweep pool -bug lost-grant -seeds 100 -show 1
seed 16: FAIL panic at 3.246143308s: panic: the pool has lost 1 of its 2 connections
```

(Which seed it is depends on the version of Go, because that compiles the program.) `dst shrink` then shows that no fault is
needed for it: the timeouts are enough.

Goroutines on wasm only take turns where they block. The engine finds races between timers, messages, timeouts
and crashes, and leaves data races to `go test -race`.

### Connections and files

A program for the simulator is a normal program with another dialer and listener. This server runs
as a node, and any client from `net/http` can talk to it from another one:

```go
l, err := guest.Listen("tcp", ":80")                      // a net.Listener
err = http.Serve(l, handler)

client := http.Client{Transport: &http.Transport{DialContext: guest.DialContext}}
resp, err := client.Get("http://server/kv/x")             // "server" is the name of a node
```

- [`sim/tcp`](sim/tcp/doc.go) makes reliable streams out of a network that loses, repeats and reorders packets: handshake,
  acknowledgements, windows, retransmission, half-closed connections, keep-alive and resets. A crashed peer does not
  say goodbye, a restarted one answers with a reset, and a partition is a connection that hangs.
- `guest.Conn` passes the conformance suite of the Go project (`golang.org/x/net/nettest`).
- Package `os` works on the [simulated disk](sim/disk) of the node: `os.OpenFile`, `Write`, `Sync`, `Rename`, `ReadDir` need no
  change at all. What was not synced can be lost or torn when the power fails. All files are in one folder.
- `guest.Begin` records what a client does, so that the answers are checked for linearizability, and `guest.Buggify`
  offers rare paths to the fault plan.

[`targets/httpkv`](targets/httpkv/target.go) puts that together: [a key-value store](guests/httpkv/kv/store.go) with an HTTP interface and a
write-ahead log with group commit, and three clients that retry. Four real Go programs run in every seed, while the
server is killed or loses power about three times in three seconds. The correct server passes. This one trusts the log that it finds after a restart, although
the process before it died before the sync, so that the next power failure takes back what was already answered:

```
$ dst sweep httpkv -bug trust-cache -stop-after 1
seed 62: FAIL linearizability at 1.614563998s: key-value store "x" is not linearizable: no order explains #20 c3 [1.605235993s, 1.614563998s] read(x) = nothing
```

One seed takes between a third and a whole second of processor time.

### A Raft cluster that was not written for this

[`targets/raftkv`](targets/raftkv/target.go) runs the published code of [raft-kv-store](https://github.com/mananbatraa/raft-kv-store) without a change: three nodes and
three clients, each a program of its own, with its write-ahead log on a simulated disk and its HTTP transport on simulated TCP. The history of the clients must be
linearizable, for all five kinds of reads that promise it, and seven rules of Raft are checked with every write to a disk and every message of a leader.

It found three ways to lose data or a node in a power failure, described with their seeds in [docs/findings.md](docs/findings.md) and fixed in
[raft-kv-store#1](https://github.com/mananbatraa/raft-kv-store/pull/1). The first one takes one crash in the first seconds of a new cluster:

```
$ dst sweep raftkv -bug found-dir-sync -stop-after 1
seed 7: FAIL invariant: storage keeps what it has confirmed at 2.480828389s: ... after a restart the storage has term 0, vote "", a log from entry 0 of term 0 to entry 0 of term 0, ...
```

With remedies for these three, 1,500 seeds pass. The six planted bugs are found within the first 20 seeds, one of them with a partition that is given instead of drawn.
A seed takes about three seconds of processor time.

### A cache that may forget

[`targets/dcache`](targets/dcache/target.go) does the same with [distributed-cache](https://github.com/mananbatraa/distributed-cache): five nodes in two shards, and three clients that use its Go SDK over the
protocol of Redis. Replication is asynchronous and there is no quorum, so some lost writes are documented behaviour. The harness checks [what is promised nevertheless](docs/DESIGN.md#testing-distributed-cache-targetsdcache),
and demands full linearizability again once the faults are over and the cluster has settled.

In the published version, 16 of 90 seeds with crashes, pauses and partitions throw away data that was safely on all replicas. It takes no more than a primary that restarts faster than the others notice:

```
$ dst sweep dcache -bug published -stop-after 1
seed 2: FAIL invariant: the last copy of a key is not thrown away at 6.4s: ... n4 had the last copy of once.ann.26 and has thrown it away by 6.3s; it was on all nodes of shard b before, and nobody has deleted it
```

[docs/findings.md](docs/findings.md) describes that and three more ways to lose data or a whole shard, all fixed in [distributed-cache#1](https://github.com/mananbatraa/distributed-cache/pull/1).

Then the simulator learned to restart a cluster politely, one node after the other, as in an update. The project promises that a node hands over its data first. 8 of 100 seeds lost some, with nothing else going wrong but links that are a little slow.
[distributed-cache#2](https://github.com/mananbatraa/distributed-cache/pull/2) fixes that:

```
$ GOTOOLCHAIN=go1.27.5 dst replay docs/findings/dcache-restarts.json -v
...
faults:
  200ms for 6ms: shutdown (n0)
  200ms for 1ms: shutdown (n1)
  510ms to the end: shutdown (n2)
  511ms: heal
FAIL invariant: a shutdown loses nothing at 24.999s: ... write(?once.bob.2, "bob.2") was confirmed, but no node has it any more
```

With all fixes, 350 fresh seeds pass that mix shutdowns with every other fault or with slow links. A seed takes about four seconds of processor time, and a test replays every run in [docs/findings](docs/findings).

## License

MIT
