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

Nothing unfinished.

## Next (run 2)

Build `sim/net` as a `sim.NetworkFactory`. `sim.UniformLatency` is the model to follow.

- Latency models (uniform, exponential tail, per-link base latency), loss, duplication, reordering, bandwidth, all per directed link with a default.
- Partitions: full split, asymmetric (one direction), bridge (one node sees both halves), isolate one node, heal. Return a clear drop reason from `Route`; it lands in the trace.
- Decide what happens to packets already in flight when a partition starts. `Route` only runs at send time. To cut them, add an optional interface in `sim` that `deliver` consults (for example `Admit(p Packet) (reason string)`), and trace the drop.
- Partition changes should be traced. `s.At(..., name, fn)` already emits a control event; a public way to emit a named fault event would serve run 4 and the viewer better.
- Fork one stream per link from the "net" stream so that traffic on one link does not shift another. Note `Sim.Hash` counts draws of the streams the kernel created only; forks of "net" are invisible to it, so either expose a draw count or accept that the trace covers it.
- Add the package to `enginePackages` in `internal/detlint/detlint_test.go` (a test fails until you do).
- Tests: same seed same hash, statistics of loss and latency, a partition matrix table, conservation (reuse the idea of `audit` in `sim/chaos_test.go`), and pingpong over the new network.

Later runs: run 3 needs `Context.Now` and timer delays to go through a per-node clock (`nodeCtx.Now`, `nodeCtx.SetTimer`), and a crash hook for the disk in `Sim.Crash`.

## Notes for runs

- Commit author: Manan Batra <159144232+mananbatraa@users.noreply.github.com> (git config in the clone).
- Target repos: raft-kv-store exposes `raft` (Transport + Storage interfaces) publicly but calls time.Now directly; distributed-cache keeps everything under `internal/` and calls net.Listen / net.Dialer directly, so its harness must live in that repo or it needs a seam PR (listener/dialer hooks in node.Config).
- go.mod says go 1.25.0 (wazero v1.12 needs it). distributed-cache is go 1.26.
- Golden hashes in `sim/chaos_test.go` and `trace/trace_test.go` pin event order and encoding. If a deliberate engine change moves them, update them in the same commit and say why.
- Keep test protocols subcritical: a node that sends more than one message per message received grows until the event budget and makes the suite crawl.
- Lint locally with golangci-lint 2.14 (`/usr/local/bin`). Version 2.6 built with Go 1.27 cannot read Go 1.27 export data; CI uses 2.6 with Go 1.25 and is fine.
