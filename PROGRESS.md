# PROGRESS

Handoff file between build runs. Read docs/DESIGN.md first.

## Schedule (15 runs, Dec 22-26 2026, 12:50 / 17:50 / 23:50 Asia/Kolkata)

| # | When | Milestone |
|---|---|---|
| 0 | Dec 21 | Repo, design doc, roadmap, CI skeleton, `sim/rng`, wasm determinism spike |
| 1 | Dec 22 12:50 | `sim` kernel: virtual clock, event queue, actor engine, crash/restart, budgets, trace hash; determinism tests |
| 2 | Dec 22 17:50 | `sim/net`: latency models, drop/dup/reorder, partitions (full, asymmetric, bridge), per-link state |
| 3 | Dec 22 23:50 | `sim/disk` (fsync semantics, crash loses unsynced writes, torn writes, bit flips, ENOSPC) + `sim/clock` (skew, drift, jumps) |
| 4 | Dec 23 12:50 | `fault`: fault plans, nemesis generators, swarm testing, BUGGIFY; `invariant` hooks |
| 5 | Dec 23 17:50 | `history` + `lincheck` (WGL, P-compositionality, counterexamples), cross-checked with porcupine, fuzzed |
| 6 | Dec 23 23:50 | `targets/toy` with planted bugs; `cmd/dst run/sweep/replay` with parallel seed sweeps and JSONL traces |
| 7 | Dec 24 12:50 | `shrink`: ddmin over faults and workload, time compression, verified repro files |
| 8 | Dec 24 17:50 | `wasm` engine: wazero host, virtual clock and sleep, seeded random, host-call bridge |
| 9 | Dec 24 23:50 | `guest` SDK: simulated net.Listener/net.Conn and storage over host calls; cross-run determinism check for wasm |
| 10 | Dec 25 12:50 | raft-kv-store harness: cluster in one guest, KV workload, Raft invariants, seed sweep, triage |
| 11 | Dec 25 17:50 | distributed-cache harness (needs a listener/dialer seam PR there), sweep, triage |
| 12 | Dec 25 23:50 | Findings: minimal repros, fix PRs in raft-kv-store / distributed-cache, docs/findings.md |
| 13 | Dec 26 12:50 | Web viewer: space-time diagram, fault bands, history panel, violation highlight |
| 14 | Dec 26 17:50 | Viewer polish, `dst bench` (events/s, time compression), nightly CI seed sweep |
| 15 | Dec 26 23:50 | Final polish: README, screenshots, docs; ALL TESTS PASSING |

## Status

- Run 0 (Dec 21): repo created; docs/DESIGN.md (architecture, two engines, determinism rules, shrinking, oracles); this schedule; CI (gofmt, vet, `go test -race`, golangci-lint v2); `sim/rng` (xoshiro256** + SplitMix64, named forks independent of parent position, Lemire bounded ints, durations, exp latency, Read) with 12 tests; `internal/spike` proving the wasm engine idea (same seed => same output; 10.7 s virtual in ~0.1 s wall) with a test that builds the wasip1 guest. All tests pass.
- Run 1 (Dec 22 12:50): milestone done. `sim` kernel (event loop, node lifecycle with crash/restart/pause/resume, timers, stable storage, pluggable `Network`, `At`/`Invoke`/`AfterEvent` harness hooks, budgets, livelock and in-flight mutation detection, typed `Failure`, `CheckDeterminism`), `trace` (events, Lamport clocks, SHA-256 hash, `Compare`), `internal/eventq`, `internal/canon`, `internal/detlint`, `targets/pingpong`. The rng golden test now pins real values (it compared the generator with itself before). About 2.2M events/s in the token-ring benchmark. 85 tests (145 with subtests) pass under -race, lint clean. Twelve deliberate engine bugs were injected by hand; two survived at first and got tests.
- Run 2 (Dec 22 17:50): milestone done. `sim/net`: per-direction links with latency (base, jitter, exponential tail), random and bursty loss, duplication, reordering, `Ordered` links, bandwidth with a queue limit; partition shapes (`Split`, `OneWay`, `Isolate`, `Bridge`, `Ring`); overlapping `Fault`s via `Inject` / `Clear` / `Heal`; per-link stats; presets `LAN`, `WAN`, `Hostile`. Kernel: `sim.Admitter` (drop on arrival), `sim.Attacher`, `Packet.Size`, `Sim.Network`, `BeginFault` / `EndFault` with trace kinds `fault-start` / `fault-end`. `rng.ExpDuration` is now fixed point, because `math.Log` may differ between platforms; the golden hashes moved for that and for `Admit`. CI also runs on arm64 and on 32-bit x86. 131 tests (220 with subtests) pass under -race, lint clean. 400 random network configurations are audited from their traces against a naive partition model, plus a short fuzz run (12k seeds). 24 deliberate bugs were injected by hand: one survived (a possible division panic for huge messages) and four were caught only by golden hashes or a related test; those got direct tests.

- Run 3 (Dec 22 23:50): milestone done. `sim/clock` (offset, drift in ppb, jumps, `Synchronize`, armed timers move when the speed changes, exact integer arithmetic). `sim/disk` (page cache versus durable state, asynchronous `Sync` / `SyncDir`, torn and reordered sectors, file size and directory journal on crash, failed syncs that lose data, ignored syncs, bit flips, full disk, I/O errors, latency, bandwidth; `disk.Replace` for atomic replacement). Kernel: `Config.Clock`, `Config.Disk`, `Context.Wall`, `Context.Disk`, `Sim.Kill` (process only) next to `Sim.Crash` (power failure), `Device` completions, trace kinds `disk`, `disk-done`, `disk-crash`. `targets/wal`: a correct write-ahead log (1000 seeds) and six planted bugs, all found. Shared arithmetic moved to `internal/model`. 200 tests (312 with subtests) pass under -race, lint clean. The disk is audited against a naive model over 1500 random runs plus a fuzz run (56k seeds). About 35 deliberate bugs were injected by hand; the 11 that survived at first and those that only a golden hash caught got direct tests. One old test (`TestCheckDeterminismFindsLeaks`) failed once by chance, because two walks over a map can agree; it now makes ten walks per run.
- Run 4 (Dec 23 12:50): milestone done. `fault`: `Plan` (timed crash, kill, pause, network, clock, disk faults and bit flips; healing; JSON with strict decoding; `Validate`, `Clone`, `Apply`), `Generate` / `Unleash` with a `Profile` (20 kinds, swarm testing, one stream per kind, `MaxDown`, `MaxDamaged`, clients). `invariant`: `Always`, `Eventually`, `Settles`, `Pending`, `Fixed`, `Monotonic`. Kernel: `Context.Buggify` with `Sim.EnableBuggify` / `DisableBuggify` / `BuggifyPoints`, trace kind `buggify`, `Failure.Check`. `disk.FlipBits` picks a file for an empty name; `net.Link` has a text form; the three `Fault` types export `Validate`. pingpong and wal now run under generated faults and must work again after healing. 257 tests (447 with subtests) pass under -race, lint clean, also on 32-bit x86. 300 generated runs are audited from their traces against a naive reading of the plan; three fuzz targets ran for 15 s each. 52 deliberate bugs were injected by hand: 9 survived at first, 5 of them got tests and 4 do not change behaviour.

- Run 5 (Dec 23 17:50): milestone done. `history`: operations with outcomes ok, fail and info, exact order by event position, `Recorder` (a client continues as a new process after an info, and may have several operations open), `Validate`, strict JSON. `lincheck`: models `Register` (with CAS), `KV`, `Queue`, `Lock`; Wing-Gong-Lowe search per key with a step budget and the verdict "unknown"; evidence both ways (an order, or a `Counterexample` with the first reply that nothing explains). `targets/register`: server and clients under `fault.Unleash`; the correct version passes 300 seeds, four server bugs and one harness mistake (a timeout recorded as a failure) are all found. 295 tests (565 with subtests) pass under -race, lint clean, also on 32-bit x86. Verdicts are compared with porcupine and brute force on about 50,000 random histories, and fuzz runs of 20 s each found nothing (about 620,000 histories in the one that was counted). The first version of the search was exponential in unknown operations; the second uses them only when nothing else leads on. About 60 deliberate bugs were injected by hand: 4 were gaps in the tests and got tests, the other survivors only cost speed or do not change behaviour, and one showed a line that was not needed.

Nothing unfinished.

## Next (run 6)

Build the toy targets and the CLI.

- `targets/toy`: replicated protocols with planted bugs and a correct version of each. A quorum register (ABD) with versions that read without writing back, use a quorum that is too small, or number writes by wall clock (last write wins). A leader election with versions that forget their vote after a crash or count a vote twice. A lock service with leases, with and without fencing tokens, where a pause or a slow clock gives two holders. Use `lincheck.Register`, `invariant.Fixed` and `lincheck.Lock`. Every bug must be found within a bounded sweep, the correct versions never fail.
- One interface for everything that `dst` can run, for example `target.Target` with a name, its bugs, a default fault profile and a setup function that returns a check of the finished run. Port `targets/register`, `wal` and `pingpong` to it; their setup lives in test files now (`scenario`, `config`), so move it out. The setup must accept an explicit `fault.Plan` as well as a generated one, for replay and the shrinker.
- A violation found by `lincheck` is not a `sim.Failure` now; the harness calls `Check` after the run. Give run results one failure type with a stable name of the oracle, because the shrinker must insist on the same one. An "unknown" verdict must be reported and counted, never taken for a pass.
- `cmd/dst`: `run` (one seed, `--check-determinism`, trace as JSONL, history as JSON), `sweep` (a range of seeds on all cores, first failures, summary by oracle, exit code), `replay` (a file with target, bug, seed and plan). Each seed is one goroutine with its own `Sim`; output must be in seed order whatever the number of workers.
- Trace output as JSONL needs a reader too, for the viewer.

## Notes for runs

- Commit author: Manan Batra <159144232+mananbatraa@users.noreply.github.com> (git config in the clone).
- Target repos: raft-kv-store exposes `raft` (Transport + Storage interfaces) publicly but calls time.Now directly; distributed-cache keeps everything under `internal/` and calls net.Listen / net.Dialer directly, so its harness must live in that repo or it needs a seam PR (listener/dialer hooks in node.Config).
- go.mod says go 1.25.0 (wazero v1.12 needs it). distributed-cache is go 1.26.
- Golden hashes in `sim/chaos_test.go`, `sim/net/laws_test.go` and `trace/trace_test.go` pin event order and encoding. If a deliberate engine change moves them, update them in the same commit and say why.
- Keep test protocols subcritical: a node that sends more than one message per message received grows until the event budget and makes the suite crawl.
- Lint locally with golangci-lint 2.14 (`/usr/local/bin`). Version 2.6 built with Go 1.27 cannot read Go 1.27 export data; CI uses 2.6 with Go 1.25 and is fine.
- No platform-dependent floats in the engine: avoid `math.Log`, `math.Exp` and the like, and write `float64(x*y) + z` to forbid fused multiply-add. `GOARCH=386 go test ./sim/... ./targets/... ./trace` runs in the sandbox; arm64 only in CI.
- `sim/net` is package `net`; code that also needs the standard library's `net` must rename one of them.
- A disk or clock package needs a stream only if it is configured, so runs without them keep their hashes.
- `sim.Crash` is a power failure and `sim.Kill` a process crash. Protocols that restart themselves after a disk error should be tested with `Kill`: the page cache then shows data that is not on the disk (`wal.TrustCache`).
- To check the tests, break the engine on purpose and see which test notices; a bug that only a golden hash catches needs a direct test.
- `fault.Generate` uses `rng.New(seed).Fork("fault")` and not `Sim.Rand`, so that a generated plan and the same plan from a file give the same hash. Keep it that way for workloads too, for the shrinker. `TestGoldenPlan` pins the generator; changing the draws of a kind invalidates recorded seeds.
- After `Plan.Heal`, packets and syncs that are under way keep their delay, and syncs queue behind each other. Give liveness checks several seconds (wal seed 160 was still waiting for slow syncs 1 s after healing; its test allows 10 s), and keep the workload going after healing.
- To print a plan as JSON for people, use an encoder with `SetEscapeHTML(false)`, or ">" in links comes out as \u003e.
- `fault.Fault` entries are independent on purpose. For shrinking, make Buggify explicit first: list the active names from `Sim.BuggifyPoints` in `Buggify.Only`, which replays to the same hash.
- `history`: positions decide the order, not times, because many events share one instant. Pass `s.Now` to the recorder, never a node's clock. A timeout is `Info`; `Fail` is only for a server that says that it did nothing.
- `lincheck`: write distinct values (`<client>.<number>`) in workloads. That finds more and is faster to check, above all for queues, which can run out of budget.
- The clients in `targets/register` must not be restarted; list them in `Profile.Clients`. `ForgetSessions` is the rarest planted bug (10 of 300 seeds), because the same request has to arrive on both sides of a crash.
- When fuzzing a target whose coverage varies (anything with JSON), add `-fuzzminimizetime 5x`, or the fuzzer spends all its time on minimizing.
- `go test -race ./...` takes about two minutes here; `fault`, `targets/wal` and `internal/detlint` are the slow ones.
