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

Nothing unfinished.

## Next (run 5)

Build `history` and `lincheck`.

- `history`: operations with client, invoke time, return time and outcome (ok, fail, info = unknown; an info operation may take effect at any later time or never). A recorder for harness code, with stable numbering, and a JSON form. A client that got no answer must not reuse its process number, as in Jepsen.
- Models: register, compare-and-swap register, key-value map, queue. A model gives an initial state, a step function that returns the next state or refuses, and a comparable state key for memoization.
- `lincheck`: Wing-Gong-Lowe with memoization on (set of linearized operations, state), partitioned by key; info operations stay open to the end. Return a counterexample: the longest linearizable prefix and the operations that block it. Add a budget on states so that a sweep cannot hang, with "unknown" as a third verdict.
- Cross-check against porcupine (`github.com/anishathalye/porcupine`, a test-only dependency) on random histories, both linearizable ones and ones with a planted violation, and against brute force on tiny ones. Fuzz it.
- detlint: add `history` and `lincheck` to `enginePackages` by hand; only `sim/` and `targets/` are found automatically.
- Then use it once end to end: a single-server register on the native engine under `fault.Unleash`, with clients in `Profile.Clients`.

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
