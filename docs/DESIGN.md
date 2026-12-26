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
8. **Explain failures.** A web page shows any seed as a space-time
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

```go
type Node interface {
    Start(ctx Context)                              // every boot, first or after a crash
    Receive(ctx Context, from NodeID, msg Message)
    Timer(ctx Context, id TimerID, tag string)
}
```

`Context` exposes `Now`, `Wall`, `Send`, `SetTimer`, `CancelTimer`, `Rand`,
`Stable` (idealised durable storage), `Disk` (a realistic file system),
`Buggify` (see below), `Logf` and `Failf`. Every event (boot, message delivery, timer,
call into a node, scheduled harness action) is an entry in one priority queue
ordered by `(virtual time, sequence number)`, so ties break
deterministically. There are no goroutines inside a simulation, so a seed
sweep can run one simulation per core in parallel.

How the kernel behaves where it matters:

- **Crash** discards the `Node` value, its timers and its pending boot. The
  node's factory builds a new value on restart. Stable storage survives.
  Packets in flight to and from the node stay in flight, and one that arrives
  while the node is down is dropped. A crash in the middle of a callback
  discards the effects of the rest of that callback.
- **Kill** ends the process but not the machine: like a crash, except that
  unsynced data survives in the page cache of the disk.
- **Terminate** asks a node to end, like SIGTERM. A node that implements
  `sim.Terminator` gets the request in a callback of its own, and may go on for as long
  as somebody lets it; any other node ends at once, as if it had been killed.
- **Restart** is its own event, so node callbacks never nest.
- **Pause** models a long GC or a suspended VM: state is kept, everything that
  comes due waits, and `Resume` releases it in order.
- **Timers** are removed from the queue when cancelled. They neither linger
  nor pull the clock forward.
- **Messages** are passed by reference. The engine hashes a canonical
  encoding (`internal/canon`) at send and again at delivery, so a message that
  changes in flight (shared memory a real network would not have) fails the
  run.
- **Failures** never panic out of the engine. A node panic, a broken assertion
  or invariant, a leaked `Context` and a livelock each end the run with a
  typed `Failure`.
- **Networks** implement `Route(packet) -> delays`: none loses the packet, one
  delivers it, several duplicate it. A network that also implements
  `Admit(packet)` is asked again when each copy arrives, so a cable can be cut
  while packets are on it.
- **Faults that last** are traced as a start and an end event that share an ID
  (`BeginFault`, `EndFault`). The subsystem that injects a fault does the
  damage; the kernel only keeps the books, for shrinking and for the viewer.

The trace hash is SHA-256 over every trace event, plus how many values each
random stream produced. `CheckDeterminism` runs a setup twice and reports the
first event where the runs differ.

### The simulated network (`sim/net`)

Every directed link has its own settings, state and random stream.

| Effect | Model |
|---|---|
| Latency | base + uniform jitter + exponential tail for a fraction of packets |
| Loss | independent, plus bursts (Gilbert-Elliott: a good and a bad state) |
| Duplication | the second copy trails the first by another latency |
| Reordering | natural overtaking from jitter, or `Ordered` links (like TCP) where only packets picked by `Reorder` are held up while others pass |
| Bandwidth | bytes per second with a sender-side queue and an optional queue limit; the size of a message is the length of its canonical encoding |
| Partitions | any set of directed links; `Split`, `OneWay`, `Isolate`, `Bridge` and `Ring` build the usual shapes |

`Inject` puts a `Fault` on top of the normal behaviour, and `Clear` removes
exactly that one. Overlapping faults combine: a link is cut while any fault cuts
it, delays add up, independent losses multiply out, the smallest bandwidth
counts. A cut drops packets sent during it and packets that would arrive during
it, unless `SpareInFlight` lets the latter through. A packet sent before a cut
and arriving after it is unaffected.

Every packet draws the same number of random values from its link's stream,
whatever happens to it. The luck of the k-th packet on a link therefore depends
on the seed, the link and k alone, so removing one fault from a schedule does
not reshuffle the luck of any other packet. (The protocol may of course react
and send different packets.)

### The simulated disk (`sim/disk`)

`sim` defines the interfaces (`Disk` for nodes, `Disks` for the
implementation) and `Config.Disk` plugs an implementation in, as for the network.
A node sees one flat directory of files.

**Time.** Operations on the page cache are synchronous and take no time, as they
only touch memory. `Sync` and `SyncDir` are asynchronous: the result arrives in a
later callback, after a latency and the transfer time, one sync at a time per
disk. That keeps the event loop simple (a callback never blocks) and makes a crash
in the middle of a sync an ordinary case.

**State.** A file has its cached content, its durable content, and for every
dirty sector and for the file size the list of states since the last sync, each
with a sequence number. A sync remembers the current sequence number and, when it
completes, makes the states up to that number durable. The directory is a durable
list of names plus a journal of changes.

**Power failure.** One of the possible outcomes is drawn:

| What | Outcomes |
|---|---|
| Sector (atomic, 512 bytes by default) | any state since the last sync, independent of other sectors |
| File size | any state since the last sync; missing data reads as zeros |
| Cutting off a file | all or nothing: cut data never comes back into a file that kept the cut, and nothing written after a lost cut survives |
| Create, rename, remove | some prefix of the changes since the last `SyncDir` |

How eagerly data survives is drawn once per crash, so that "everything lost" and
"everything kept" come up often. `Config.Crash` can fix either.

| Fault | Effect |
|---|---|
| `SyncError` | the sync fails; a random part of the data reached the disk, the rest is lost although reads still show it, and the next sync succeeds without it (fsyncgate). Directory changes stay pending |
| `IgnoreSync` | the sync reports success and does nothing |
| `Corrupt`, `FlipBits` | wrong bits, at sync time or later |
| `Full` | no free space; a write that does not fit is cut short |
| `WriteError`, `ReadError`, `Delay`, `Bandwidth` | as the names say |

A test drives the disk with random operations next to a naive model that
remembers every state a file ever had, and checks each crash against it.

Not modelled: subdirectories, hard links, open handles, read latency, and
sectors that a failing write destroys.

### Reliable streams (`sim/tcp`)

`sim/net` moves single packets. Real programs expect TCP, and the interesting failures are those that TCP does not hide: a
connection that hangs in a partition, a reset after a restart, a request that was carried out although its answer was lost.
So `tcp.Stack` is a small TCP implementation on top of `Context.Send`, for guests and for native nodes alike.

| Part | How |
|---|---|
| Interface | calls (`Dial`, `Listen`, `Write`, `Consumed`, `CloseWrite`, `Close`) and events (`Opened`, `Accepted`, `Received`, `Ended`, `Writable`, `Failed`). The node passes messages and timers on |
| Identity | both sides draw a random number for each connection. A packet with another number belongs to an older connection and gets a reset, so nothing depends on ports that are used again |
| Loss | cumulative acknowledgements, retransmission with doubling times, fast retransmission after three copies, reassembly of overlapping segments |
| Flow control | a window per direction; a sender without room asks for it from time to time |
| End | half-closed connections; a closed one lingers to confirm the end once more; unread data turns a close into a reset, as on Linux |
| Silence | keep-alive probes, and a timeout after which a connection fails |
| Crash | the memory of the node is gone, so the next packet of the peer gets a reset. A process that merely ends closes its connections |
| Itself | packets of a node to itself do not use the network, but take 20 µs. Without that a program that talks to itself could stay in one instant forever |

There is no congestion control. The tests send random streams through bad networks and compare every byte, and play the other side
by hand, packet by packet, for what happens in rare cases.

### Simulated clocks (`sim/clock`)

Every node has a monotonic clock (`Now`, timers) and a wall clock (`Wall`). Both
run at a rate that is off by the node's drift, in parts per billion; the wall
clock also has an offset and can jump. The engine asks the clock at which true time
a timer comes due and queues it there. When a fault changes the drift, the clock
calls `Sim.ClockChanged` and the pending timers are queued again. The arithmetic
is exact (128-bit integers, no floats): a timer goes off at the first nanosecond
at which the node's clock shows its deadline. Trace times are true times.

### Fault plans (`fault`)

A `Plan` is a list of timed faults, a time at which everything heals, and
settings for Buggify. Each entry says when it begins, how long it lasts, and one
thing to do: crash, kill, shut down or pause nodes, make links, clocks or disks worse, or
flip bits on a disk. `Plan.Apply` checks the plan and schedules it.

- **Plain data.** A plan has a JSON form for people (`"at": "1.5s"`,
  `"links": ["n0>n1"]`), and a plan read back from JSON replays to the same
  hash. Unknown fields are errors: a misspelt fault would silently not happen.
- **Entries are independent.** Overlapping entries nest: a node stays down until
  the last crash that wants it down has ended. So an entry can be removed or
  shortened without changing what the others mean, which the shrinker relies on.
- **Healing** ends all faults, restarts and resumes all nodes, sets the wall
  clocks right and turns Buggify off. Packets and syncs that are under way keep
  their delays.

`Generate` draws a plan from a seed and a `Profile`.

| Idea | How |
|---|---|
| Swarm testing | each plan uses each kind of fault with probability 1/2, with its own average number (1 to `MaxFaults`) and duration; `Steady` uses all kinds |
| Arrival | faults of a kind form a Poisson process with exponential durations |
| Independence | one random stream per kind, so switching a kind off leaves the others alone |
| `MaxDown` | at most so many nodes crashed, killed or paused at once; the kinds share this limit, which is the one exception to independence |
| Silent damage | kinds that destroy durable data without an error (lost syncs, corruption, bit flips) must be asked for, and hit the same `MaxDamaged` nodes for the whole run: no protocol survives them on every copy |
| `Aftershocks` | the probability that a crash or kill is followed by a crash of the same nodes soon after they are back. A program that recovers wrongly often shows it only then, and independent crashes almost never come so close together. It has a stream of its own, so it adds faults and changes none |
| `Shutdown` | nodes are asked to end, have the duration of the fault to do so, are killed if they are still running, and start again. Only programs that react to such a request have it, so it is not in `Kinds()` but in `SpecialKinds()`, and a target asks for it. Half of the plans with shutdowns also have a rolling restart: all nodes, one after the other |
| Clients | never fail themselves, but end up on either side of a partition or see both |

The plan does not come from a stream of the run but from the seed directly, so
that a run with a generated plan has the same hash as one with the same plan read
from a file.

**Buggify.** `ctx.Buggify("name")` marks a place where the code under test can take
a rare but correct path. In each run a random part of the points is active, and
an active point says yes with some probability. Every point has one stream per
node. `Only` lists the active points explicitly, for shrinking. Without a plan it is
always false and leaves no mark on the run.

### Invariants (`invariant`)

`Always` checks a property after every event. `Eventually` wants a condition to
hold at some moment within a deadline, `Settles` wants it to hold from the deadline
on. Both start counting at a given time, normally when the plan heals.
`Pending` names those that the run was too short to decide. `Fixed` (a key
never changes its value) and `Monotonic` (a value never goes down) keep the history
that such properties need. A `Failure` carries the name of its check, so that the
shrinker can insist on the same one.

### Client histories (`history`)

A history lists what clients asked for and what they were told, with Jepsen's
three outcomes: `ok` with a reply, `fail` (certainly no effect, ever) and `info`
(nobody knows: every timeout). The simulator runs one event at a time, so the
recorder can number invocations and completions exactly. These positions, not the
times, decide what happened before what. After an `info` the client continues as a new process,
because the old operation may still be at work. Calls and replies are plain strings,
so that a history has one JSON form for every target, the CLI and the viewer;
a history read from a file must be one that a recorder could have written.

### Linearizability (`lincheck`)

A model is a sequential object: an initial state, a step function that
accepts or refuses a reply, and a key that identifies a state. There are models for registers
with compare-and-swap, a key-value store, queues and locks.

The checker is a depth-first search in the manner of Wing and Gong, with Lowe's
memo of (operations done, state). Keys are checked apart. The set of operations done is stored
as the number of full words before it and the few words after them, so that a history of
50,000 operations takes memory in proportion to its length.

Operations with unknown outcome are what makes such a search explode, and
fault injection makes many of them. They are therefore not part of the ordinary search tree. A
node first tries every known operation. Only when none of them leads on does it look at the states
that unknown operations can bring about, one more at a time, so that those that use the fewest come first.
A memo entry holds the smallest sets of unknown operations with which a state was
reached, and a larger set is not looked at again: whatever it can explain, the
smaller one can too. Of equal unknown operations the one invoked first is used
first. In the hardest random histories of the tests this took the search from 690,000
steps to 51,000.

The budget is counted in steps and not in seconds, because a verdict that
depends on the machine would not be deterministic. When it runs out the verdict
is "unknown", never "fine". Queues are the case where that happens: their state is the
order of everything in them, so few paths meet again. Distinct values help.

A counterexample names the *culprit*: the first reply that nothing can
explain, given what was known when it came. The history is cut off at one reply after the
other (by halves) to find it, with later replies treated as unknown. It also has the longest order that is possible
and the operations that are stuck after it, each of which the model refuses.

Tests compare the verdicts with porcupine and with a brute-force search that
shares no code with the checker, replay every order that is offered as evidence, and check
every claim of every counterexample, over 48,000 small random histories, 3,200
larger ones and a fuzz target.

### Targets and verdicts (`target`)

A `Target` is everything that `dst` has to know about a system: its network, clocks
and disks, and a `Setup` function that adds nodes, workload and checks to a fresh run
and returns an `Instance`: which faults it is made for, its invariants, and the
history with its model. A planted bug is another `Setup`.

A `Spec` (bug, seed, plan) selects one execution. Without a plan one is drawn from the
seed; the `Report` always has the plan that was carried out, and running that gives
the same hash. An explicit plan must heal by the time that the target expects, because
its liveness checks would blame a correct system otherwise.

All oracles report through one `Failure`. Its `Oracle` is a stable name without
details of the run (`assertion`, `invariant: one leader per term`, `linearizability`,
`determinism`), which is what the shrinker compares. The engine's failures come first; the
history is only judged if there is none. There are three outcomes:

| Outcome | When |
|---|---|
| `fail` | an oracle found a violation, even if the run was cut off |
| `unknown` | none did, but the run hit a budget, a liveness deadline lies after its end, or the linearizability check ran out of steps |
| `pass` | everything was checked |

A spec can also limit the workload, for the shrinker. A `Load` says when it begins, after how
many operations it ends, and which single ones to leave out. The clients ask a `Gate` before every operation;
they make their random choices in any case, so that leaving one out changes little about the next. Without limits
the gate changes nothing, and seeds keep their hashes. With limits a target must not check that operations go on after
healing, because there may be none left.

`CheckDeterminism` runs a spec twice and compares the traces, and also what is not in the
trace: the plan, the history and the verdict.

A `Repro` is a spec with its explicit plan and what it leads to, as strict JSON with a
version. A replay is *exact* (same hash), *the same outcome* (same oracle, but the code
has changed since) or *none*.

### Sweeps (`sweep`)

Runs share nothing, so a sweep runs one per core. The reports come out in the order of the
seeds: a bounded queue holds a place for every seed that was handed out, and the caller waits for
the first. Stopping after the n-th failure therefore stops at the same seed with any number of
workers.

### Benchmarks (`bench`)

`dst bench` runs the same seeds in several rounds and with several numbers of workers, one round of each in turn, and reports the median. Every
round adds up its work, including a hash of the hashes of all runs, and must agree with the first. What was run goes to standard output and
what was measured to standard error, because the output of `dst` depends on its arguments only.

`cmd/dst` holds 128 MiB that nobody touches. The Go runtime collects garbage when the heap has doubled, and the heap of a simulation is so
small that this happened all the time and kept the workers waiting. With the ballast the heap has to grow by that much first. A higher `GOGC` would do the same
for the small targets, but would multiply the 512 MiB that a run of `dcache` needs.

### The nightly sweep

`.github/workflows/nightly.yml` runs a job per target with seeds that nobody has seen: they begin at 10^12, and those of `ci.yml` are below that. `scripts/nightly.sh`
does the work and can be run by hand: it sweeps, shrinks the first failure of every oracle for at most 20 minutes, and makes pages. They are uploaded with the files for `dst replay`. CI runs the
script with a planted bug.

### Trace files (`trace`)

`trace.Writer` is a sink that writes JSON Lines: a header with the version, then one event per line,
with times in nanoseconds and digests as hexadecimal strings. `trace.Read` gives back exactly
the same events; text that is not valid UTF-8 travels as base64.

### Engine 2: WebAssembly engine (`wasm/`) for real Go code

Real services use goroutines, channels, `time.Now`, `time.After` and
`crypto/rand`. Rewriting them as actors is not an option. Instead the program
is compiled with `GOOS=wasip1 GOARCH=wasm` and executed inside
[wazero](https://wazero.io), a WebAssembly runtime in pure Go.

**A guest is a node.** `wasm.New` returns an ordinary `sim.Factory`. Each node of a cluster is an instance
of its own, with its own memory, clocks and random stream, and not a goroutine in one big guest. So
everything that engine 1 can do to a node works unchanged: a crash destroys the instance, a
pause delays its timers, a clock fault changes what `time.Now` says on this node only, and `target`, `sweep`
and `shrink` need no special case.

**Control flow.** The program calls the host, and never the other way round, but the event loop has to run
while the program sleeps. So the program runs in a coroutine (`iter.Pull`). It gets control in a
callback of its node and keeps it until it sleeps; then the host function suspends the coroutine and the callback returns.
There is still only one thing going on at a time, and no goroutine is scheduled by chance.

```mermaid
sequenceDiagram
  participant L as event loop
  participant N as Guest (sim.Node)
  participant P as Go program (coroutine)
  L->>N: Start
  N->>P: resume
  P->>P: goroutines run until all are blocked
  P->>N: poll_oneoff: until T, or inbox
  N->>L: SetTimer(T), return
  L->>L: other events
  L->>N: Receive: a message before T
  N->>P: frame in the inbox, resume
```

| What the program sees | Where it comes from |
|---|---|
| Clocks | `Context.Now` and `Wall` of the node. They stand still while the program computes |
| `poll_oneoff` | the only place where time passes. The Go runtime calls it when all goroutines are blocked, with its next timer and the descriptors that somebody reads from |
| `random_get` | the node's random stream. The runtime takes the seeds of maps, `select` and `math/rand` from it |
| stdout, stderr | a log event per line |
| Arguments, environment | `wasm.Config` |
| Files | the disk of the node, as the folder `Config.Dir`; see below. Without it, opening a file fails with "no such file". Any change that cannot be simulated, and every other function of WASI, ends the run with a message instead of pretending |
| Host calls | functions by name, defined by the harness (`Config.Calls`) and by extensions: `dst.call` and `dst.take`. `dst.fail`, `dst.buggify` and `dst.signals` always exist |
| Inbox | descriptor 3, a stream of frames that `Guest.Post` and `PostOn` append to. A frame has a length, a channel (the harness or connections) and a body. As it is non-blocking, the runtime itself waits for "T or a frame" |

**Files.** The Go runtime for wasip1 already turns package `os` into calls of WASI, so programs need no change: `wasm` answers these calls from
`sim.Disk`. The disk is one flat folder, which the program sees as `Config.Dir`. An open file follows when it is
renamed, and lives on in memory when it is removed or replaced, as on Unix. Everything works on the page cache and takes no time,
apart from `Sync`, on a file or on the folder. That is a system call for a program with a single thread, so **all
goroutines wait until the disk is done**, while messages queue up. A real server would go on in its other threads; races
between a sync and other work of the same process are therefore not found. A random sequence of operations gives the same results as on the real file system of the
machine that runs the test.

**Extensions.** A `wasm.Extension` adds host calls to a program and sees the messages and timers of its node first. Package
`wasm/bridge` has two. `Connections` runs a `tcp.Stack` for the program and turns its events into frames; package `guest` makes `net.Listener` and
`net.Conn` of them, with deadlines. The stack is part of the operating system and not of the program: when a program ends, what it has written is
still sent. `Workload` lets a program be a client, whose operations go into a `history.Recorder` and are asked of the `target.Gate`, so that the
shrinker can leave them out.

One goroutine of package `guest` reads the inbox for all others. It waits there forever, so the Go runtime cannot tell that all others are blocked:
in a program that uses connections, a deadlock has to be found by a check for progress (`Recorder.Answered`).

**Asking a program to end.** wasip1 has no signals. A program that calls `guest.Terminated` gets a channel that is closed when `Sim.Terminate` asks it to end. It then
does what a real one does in its handler for SIGTERM, for example shut down a server, and exits. A program that has never called it is killed at once, which is what SIGTERM does without a handler.

**How a program ends.**

| End | Failure |
|---|---|
| `os.Exit(0)`, end of `main` | none; `Guest.Exited` tells |
| another exit code | `exit` |
| panic, fatal error of the runtime, trap | `panic`, with the stack trace of the program |
| all goroutines blocked for good | `deadlock`. A program that waits for the inbox is idle, not deadlocked |
| too many host calls without sleeping | `livelock`. The Go runtime looks at the clock whenever it switches goroutines, so a loop with `Gosched` is counted |
| two billion rounds of loops without sleeping (`Config.MaxSteps`) | `livelock`, too |

**Counting steps.** A program that computes forever never gives control back. A limit in seconds would make the verdict depend on the
machine, and wazero's own way to interrupt a program takes about half of the time of a run. So `wasm` changes the program before it is
compiled (`meter.go`): every loop counts down a global variable, and traps at zero. The engine sets it again whenever the program gets
control. The same loop therefore ends after the same step on every machine, and the count is part of the digest below. The rewriter reads every instruction of a module, and refuses one that it does not know instead of guessing.

**Determinism check.** Whenever the program sleeps, the trace gets a `guest` event with a digest of all its host calls, of what they
answered, and of the steps it took. Two runs that differ in anything are told apart there, even if the program prints
nothing. Machine code and wazero's interpreter give the same trace, and a test compares them.

**Limits.** Goroutines switch only where they block, so data races and races that need preemption cannot
happen (`go test -race` is for those). The seeds of a program belong to its binary: another version of Go
compiles another program, and the same seed is then another run. The interpreter, which is used on
processors without a compiler in wazero, ends programs with more than 2000 nested calls.

**Resources.** An instance has memory and a coroutine that the garbage collector does not free. A node can therefore implement
`sim.Closer`; the engine closes it when it crashes and in `Sim.Close`. Compiling a Go program to machine code takes about a
second (ten with the race detector), so `guests` keeps the result in the cache folder of the user. Starting an instance takes about
6 ms.

The programs are in `guests/` and are built when they are first needed. `DST_GUESTS` names a folder of
programs that were built before.

A folder in `guests/` can be a module of its own. That keeps the needs of a program, such as a newer Go, out of the module of the simulator, and it opens a door: the
go command decides by the path of a module what it may import, so a module called `github.com/mananbatraa/distributed-cache/simulated` can use the `internal` packages of
that project, wherever it is stored. Another file next to `go.mod`, such as `published.mod`, makes the same program with other versions of its dependencies, under the name `dcache@published`.

The host keeps one answer to a host call at a time, and the program allocates the memory for it in between. That can start the garbage collector, which lets other
goroutines run, so `guest.Call` holds a lock. Without it, a call in another goroutine replaced the answer. `targets/dcache` found that: a client read `OK`, the answer to somebody else's write.

## Packages

| Package | Responsibility |
|---|---|
| `sim/rng` | Seeded PRNG (xoshiro256**, seeded by SplitMix64), forkable streams per subsystem so adding a fault type does not perturb the workload stream |
| `sim` | Virtual clock, event queue, actor engine, crash/restart, run loop, budgets (max time, max events) |
| `sim/net` | Simulated network: latency models, loss, duplication, reordering, partitions, bandwidth, per-link state |
| `sim/disk` | Simulated disk: page cache vs durable state, fsync, crash drops unsynced data, torn writes at sector granularity, bit flips, ENOSPC, latency |
| `sim/clock` | Per-node clocks with offset, drift and jumps on top of the global virtual time |
| `fault` | Fault schedule (timed list of fault events), nemesis generators, swarm testing (each seed enables a random subset of fault types), BUGGIFY knobs |
| `history` | Client operation history (invoke/ok/fail/info): recorder, validation, JSON |
| `lincheck` | Models (register with CAS, KV, queue, lock) and the linearizability checker: Wing-Gong-Lowe search with memoization, per-key partitioning (P-compositionality), counterexample extraction; cross-checked against porcupine in tests |
| `invariant` | Safety checks after every event, liveness checks with a deadline, history for the usual shapes of invariants |
| `trace` | Structured trace of every event with Lamport clocks, trace hash, first-divergence comparison, JSON Lines writer and reader |
| `target` | What a testable system is: setup, bugs, oracles behind one kind of failure, repro files |
| `sweep` | Many seeds on all cores, with reports in the order of the seeds |
| `bench` | How fast a target runs, with a check that every round did the same |
| `internal/eventq` | Pending-event queue: total order by (time, sequence), O(log n) removal by handle |
| `internal/canon` | Canonical bytes of any Go value, for payload digests |
| `internal/detlint` | Type-aware lint that keeps nondeterminism out of the engine |
| `internal/model` | Arithmetic shared by the simulated devices: latency distribution, transfer times, saturating sums |
| `targets/wal` | Write-ahead log on the simulated disk, with six planted storage bugs that the tests must find |
| `targets/pingpong` | Tutorial protocol: exactly-once pings over a bad network with crashes |
| `targets/register` | A server with named registers and its clients, checked for linearizability, with four planted server bugs and one mistake of the test harness |
| `shrink` | Delta debugging (ddmin) over faults, places, rare paths and operations, weaker effects and shorter times; every candidate is a full deterministic run |
| `wasm` | Runs a Go program as a node: wazero host with virtual time, seeded randomness, budgets, host calls and an inbox |
| `wasm/bridge` | Extensions of `wasm`: connections for programs, and programs as clients whose operations are recorded |
| `sim/tcp` | Reliable streams over the simulated network, for guests and native nodes |
| `guest` | Linked into programs that run as nodes: `Listen`, `Dial`, `Conn`; `Begin` and `Pause` for clients; `Failf`, `Buggify`, `Call`, `Recv` |
| `internal/wire` | The names and the encoding that `guest` and `wasm/bridge` share |
| `guests` | Builds, compiles and caches the programs in its folders |
| `guests/pool`, `targets/pool` | An ordinary Go program with goroutines that share a pool of connections, with five planted bugs, and its harness |
| `guests/httpkv`, `targets/httpkv` | A key-value server with `net/http` and a write-ahead log, and its clients, each a program of its own, with seven planted bugs |
| `targets/abd` | Quorum register without a leader, with five planted bugs, checked for linearizability |
| `targets/election` | Leader election by terms and votes, with four planted bugs, checked by invariants |
| `targets/lease` | Lock service with leases, and storage with fencing tokens, with four planted bugs |
| `targets` | The list of all targets |
| `guests/raftkv`, `targets/raftkv` | The nodes and clients of raft-kv-store as programs, and the harness that checks them; see below |
| `internal/slow` | Whether real programs run slowly in this build (race detector, 32 bits), so that tests do fewer runs |
| `guests/dcache`, `targets/dcache` | The nodes and clients of distributed-cache as programs, in a module of their own, and the harness that checks them; see below |
| `targets/findings` | A test that replays every run in `docs/findings`, with the version of Go it was found with |
| `cmd/dst`, `internal/cli` | CLI: `list`, `run`, `sweep`, `replay`, `shrink`, `view`, `bench` |
| `viewer` | Turns a run into a web page with a space-time diagram; see below |

## Testing raft-kv-store (`targets/raftkv`)

[raft-kv-store](https://github.com/mananbatraa/raft-kv-store) is an ordinary dependency in `go.mod`, and none of its code is changed: its Raft,
write-ahead log, HTTP transport, server and client run as they are. What the harness needs is put around the interfaces that the project has anyway:

| Part | What it does |
|---|---|
| `relay` | The transport dials with package `net`, which on wasm only has a loopback inside of the program. A relay accepts there and dials through the simulated network, like the sidecar of a service mesh |
| `witness` | Wraps storage, transport and vote handler, and reports to the harness what a node has stored, what it votes and what it sends as a leader |
| `mistake` | Plants six bugs at the same interfaces, for example a storage that confirms before it syncs |
| `mend` | Opens the storage with a remedy for each mistake that the simulator has [found](findings.md) in the published version. The correct version of the target has all remedies, and each bug called `found-...` leaves one out |

Clients see linearizability violated only when they look at the right time. So the harness also follows the logs of all nodes, from the reports, and compares them after every step
with seven rules: one leader per term, one vote per node and term, logs that agree on an entry agree on all before it, a leader has every
committed entry, committed entries never change, they are on the disks of a majority, and a node finds after a restart
all that its storage had confirmed. An entry counts as committed when a leader says so, and the rules then follow it
back through the terms of the entries before it. Where an entry comes from is always known, and the tests check that ("entries of unknown origin" is zero).

A run has three nodes, three clients and 6 s of virtual time. The faults end after 3 s. Clocks drift by up to 4%, less than the 10% for which
raft-kv-store promises its lease reads. After healing every client has 3 s to get an answer: a disk may need one for a sync that it has begun, then there is an election, and a
client that has failed for a while waits up to half a second between attempts.

## Testing distributed-cache (`targets/dcache`)

[distributed-cache](https://github.com/mananbatraa/distributed-cache) speaks the protocol of Redis, has shards with replicas, finds dead nodes by gossip, and keeps everything in memory. Its code
is unchanged: `guests/dcache` starts `internal/node` with the flags that an operator would use, and the clients use its Go SDK. It dials and listens with package `net`, which on wasm is a loopback
that takes any address. So every program has a relay for each other node, at the address where the code expects that node.

A run has five nodes (a shard with two replicas, one with a single one), three clients and 25 s of virtual time. The faults, on average up to four of a kind, end after 8 s. Then the clients pause until 21 s, because the project needs that
long at worst: 3 s until a node is dead, 1 s until it is replaced, 5 s until the next contact with a seed, and 5 s between the attempts of a replica to connect.

**What can be checked?** A cache may forget. Replication is asynchronous, there is no quorum, and the README of the project says that a crash can lose the last writes and a partition the writes of
one side. Checking the whole history for linearizability would report what is documented. The harness checks what remains:

| Rule | What it says | What excuses a violation |
|---|---|---|
| one cluster after healing | all nodes see the same members and primaries by 21 s, and it stays that way | nothing |
| replicas have what their primary has | one second after the last write, the nodes of a shard are equal, and no node has keys of another shard | nothing |
| the last copy of a key is not thrown away | a key that was on all nodes of its shard, and that nobody deletes, is still somewhere | a crash of the last node that had it, but not a shutdown |
| a shutdown loses nothing | a key that was confirmed, and that nobody deletes, is still somewhere at the end, even if it never got to a replica | a crash or a shutdown that was not completed in time since the write; nodes that were paused or could not talk to each other since 12 s before it. Links that are up to 200 ms slower are no excuse |
| a replaced value does not come back | no read returns a value that was replaced by a confirmed write | trouble with the network in the 12 s before, or a crash within 1 s after the write |
| expired values are gone | no read returns a value after its time to live | nothing |
| values were written | no read returns what nobody has written under that key | nothing |
| linearizability | of all operations from 21 s on, whatever is in the cache then | nothing |

The nodes report their view and all their keys every 100 ms. Keys come in three kinds, because each rule needs other ones: `hot` keys are written, read and deleted by all clients, `once` keys are written a single time and stay,
and `brief` keys expire after 300 ms. In the history, operations during the trouble have a mark in front of their key, and the model for linearizability allows everything for those.

Nodes are also shut down, alone and one after the other, as an operator does for an update. The harness asks with `Sim.Terminate`, and `guests/dcache` answers with what the server of the project does after SIGTERM: `Shutdown` with 30 s to hand
over what it has. A node that ends by itself after that has *left*, and one that is killed because its time is up has crashed.

A key can be on its way from one node to another between two reports. The rule for the last copy therefore waits until all nodes that were running have reported again.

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

## The viewer (`viewer`)

`dst view` writes one HTML file per run. There is no server and no build step: `go install` has to give a complete program, so the page is plain
JavaScript that is embedded as it is, and not the React application that was planned first.

| Part | What it does |
|---|---|
| `Builder` | A trace sink that reduces the events to a `Model` during the run: a send, its deliveries and its losses become one message, boots, crashes and pauses the states of a node, the start and the end of a fault a band. Timers, and the steps of guests, which are 98% of a run of `dcache`, are only counted |
| `Model.AddHistory`, `Failure` | The operations of the clients, and the counterexample of `lincheck` by their numbers |
| `Write` | Puts the model as JSON, the style and the two modules into a page. An import map with `data:` URLs lets a module import the other one within a file |
| `assets/layout.js` | Pure functions: zoom, ticks, rows of bands, lanes, causal past and future, playing back, addresses. Tested with `node --test` |
| `assets/app.js` | Draws on a canvas and handles input. Tested in Chromium with Playwright |

- **Causal past.** Selecting an event fades everything that is not in its past, which is Lamport's happened-before. Per node, the past is a prefix of its events, so it is one number per
  node. Going through all arrivals from the last to the first finds them in one pass: an arrival that is in the past adds the events of the sender up to the send. A test compares it with a search
  over all chains of messages in 200 random traces. A crash does not cut the past, because the disk survives it.
  The future is the same in the other direction, from the first arrival to the last, and a test checks that an event is in the future of another if and only if that one is in its past.
- **Playing back** draws nothing new: the cursor dims what is right of it, and a message that is under way is where its line crosses the cursor.
- **Links.** The part of the address after `#` has the view, the cursor and the selection. What does not fit the run is ignored.
- **Text is never code.** A trace holds text from the system under test. It is escaped in the JSON, the page only ever sets text and no HTML, and its content
  security policy forbids it to load or send anything.
- **Honest when there is too much.** Above 6,000 messages in the picture it draws every n-th and says so.
- **Traces from files** are checked while the model is built: time that goes back, arrivals that were never sent, or a history of another run are errors.

## Determinism rules (enforced)

- No goroutines, `time`, `math/rand` global or map iteration inside the
  native engine. `internal/detlint` type-checks the engine packages in a test
  and fails on any of them; an exception needs `//dst:allow <reason>`.
- Every random choice draws from a named stream forked from the seed.
- No floating point result may depend on the platform. Go's `math.Log`
  is assembly on amd64 and portable code elsewhere, and on arm64 the compiler
  fuses `x*y + z`, so the last bit can differ. `sim/rng` computes exponential delays in fixed point, and CI
  compares golden hashes on amd64, arm64 and 32-bit x86.
- The trace hash covers every event; `dst run --check-determinism` runs each
  seed twice and fails on any difference. CI runs it on a seed sample.

## Shrinking

A failing run is described by `(seed, fault plan, workload)`. The shrinker (`shrink`) replays
it, lists the rare paths that were active in the plan (which gives the same hash), and then repeats these passes until none of them
helps any more:

| Pass | What it tries |
|---|---|
| Faults, rare paths | ddmin over the list |
| Operations | end the workload earlier; begin it later; ddmin over single operations |
| Places | ddmin over the nodes and links of each fault |
| Effects | leave out one of several effects of a fault, then smaller delays and clock errors |
| Times | heal earlier, move everything together, shorten each fault and move it, all to round numbers |
| Other seeds | one fault less, or fewer operations, with each of the seeds 0 to 99 (optional) |

Every candidate is a full deterministic run, and is kept only if the same oracle fails.

- **Termination.** A run has a `Size`: faults, rare paths, operations, places, effects, strength and
  time, compared in this order. Only a smaller run replaces the best one, whatever a pass proposes, so the
  search cannot go in circles. A budget of runs bounds it as well.
- **Parallel, but deterministic.** A pass offers a list of candidates, the smallest first. They run on all
  cores, but the first one in the list that fails wins, and only those up to it are counted and remembered. The result, the
  number of runs and every step are therefore the same with one worker or sixteen.
- **Local minimum.** At the end, removing any one fault, place, rare path or operation makes the failure go away.
  There may be a smaller run that takes two changes at once.
- **Other seeds.** Beginning the workload later or leaving out an operation changes the luck of everything that follows,
  so few operations rarely fail with the original seed even if they could. Trying others took `forget-sessions` from 97
  operations to one. The seed in the file is then another; `-seeds 0` avoids that.
- **Same oracle, not same bug.** A system with two bugs behind one oracle can slip from one to the other, as with
  every shrinker.
- **Verified.** The result is run twice more, compared event by event, and must have the hash that
  goes into the file.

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
