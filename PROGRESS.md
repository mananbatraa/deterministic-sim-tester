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

Nothing unfinished.

## Next (run 3)

Build `sim/disk` and `sim/clock`. `sim/net` is the model to follow: config checked by `New`, faults injected and cleared by ID, `BeginFault` / `EndFault` for the trace, a stream per device, a fixed number of draws per operation, an audit test against a naive model.

Disk:

- One disk per node, reached through the node's Context. Decide how: a `Disk()` method on `sim.Context` that returns an interface defined in `sim`, with the implementation in `sim/disk` (so `sim` does not import it), wired by a `Config.Disk` factory like `Config.Network`.
- Files with a page cache and a durable image; `Sync` moves one to the other. Decide between synchronous calls and completions delivered as events. Latency needs the latter, or a rule that charges the time to the node.
- `Sim.Crash` needs a hook for the disk: drop unsynced writes, or keep a random subset at sector granularity (torn writes). File creation and rename need a directory sync to survive.
- Faults: bit flips, ENOSPC, I/O errors on write and on fsync (after a failed fsync the dirty pages are gone, as on Linux), slow disk.
- Keep `Stable` as the idealised storage for protocols that do not test their disk code.

Clock:

- `nodeCtx.Now` and the delay in `nodeCtx.SetTimer` go through a per-node clock: offset, drift rate, jumps. Trace times stay global.
- Timers in Go run on the monotonic clock: drift affects them, jumps of the wall clock must not. That suggests a separate `Wall()` next to `Now()`.
- Integer or rational arithmetic only (drift in parts per billion), no floats.

Add both packages to `enginePackages` in `internal/detlint/detlint_test.go`.

For run 4: `net.Fault` is plain data (links, durations, probabilities), so a fault plan can hold it directly and turn it into JSON. `net.randomFault` in `sim/net/laws_test.go` is a starting point for a nemesis generator.

## Notes for runs

- Commit author: Manan Batra <159144232+mananbatraa@users.noreply.github.com> (git config in the clone).
- Target repos: raft-kv-store exposes `raft` (Transport + Storage interfaces) publicly but calls time.Now directly; distributed-cache keeps everything under `internal/` and calls net.Listen / net.Dialer directly, so its harness must live in that repo or it needs a seam PR (listener/dialer hooks in node.Config).
- go.mod says go 1.25.0 (wazero v1.12 needs it). distributed-cache is go 1.26.
- Golden hashes in `sim/chaos_test.go`, `sim/net/laws_test.go` and `trace/trace_test.go` pin event order and encoding. If a deliberate engine change moves them, update them in the same commit and say why.
- Keep test protocols subcritical: a node that sends more than one message per message received grows until the event budget and makes the suite crawl.
- Lint locally with golangci-lint 2.14 (`/usr/local/bin`). Version 2.6 built with Go 1.27 cannot read Go 1.27 export data; CI uses 2.6 with Go 1.25 and is fine.
- No platform-dependent floats in the engine: avoid `math.Log`, `math.Exp` and the like, and write `float64(x*y) + z` to forbid fused multiply-add. `GOARCH=386 go test ./sim/... ./targets/... ./trace` runs in the sandbox; arm64 only in CI.
- `sim/net` is package `net`; code that also needs the standard library's `net` must rename one of them.
