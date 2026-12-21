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

- Run 0 (Dec 21): see bottom.
- Run 0 (Dec 21): repo created; docs/DESIGN.md (architecture, two engines, determinism rules, shrinking, oracles); this schedule; CI (gofmt, vet, `go test -race`, golangci-lint v2); `sim/rng` (xoshiro256** + SplitMix64, named forks independent of parent position, Lemire bounded ints, durations, exp latency, Read) with 12 tests; `internal/spike` proving the wasm engine idea (same seed => same output; 10.7 s virtual in ~0.1 s wall) with a test that builds the wasip1 guest. All tests pass.

## Next (run 1)

Build `sim`: virtual clock, (time, seq) event heap, actor `Node` API (Start/Receive/Timer), `Context` (Now, Send, SetTimer, CancelTimer, Rand, Log), crash/restart (drop volatile state, keep disk), run budgets, trace events + trace hash, determinism tests (same seed => same hash; GOMAXPROCS independence), a ping-pong example protocol.

## Notes for runs

- Commit author: Manan Batra <159144232+mananbatraa@users.noreply.github.com> (git config in the clone).
- Target repos: raft-kv-store exposes `raft` (Transport + Storage interfaces) publicly but calls time.Now directly; distributed-cache keeps everything under `internal/` and calls net.Listen / net.Dialer directly, so its harness must live in that repo or it needs a seam PR (listener/dialer hooks in node.Config).
- go.mod says go 1.25.0 (wazero v1.12 needs it). distributed-cache is go 1.26.
