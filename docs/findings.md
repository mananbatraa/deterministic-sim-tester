# Findings

What `dst` has found in real projects. All of it was unknown before.

A seed belongs to the version of Go that compiles the programs. The seeds here are from Go 1.27; with another version, `dst sweep` finds the same
mistakes with other seeds. The smallest runs were found by `dst shrink`, which also tries other seeds. The files in [findings/](findings) have the small runs, for `dst replay FILE`. "Another execution" is the normal
answer after any change to the programs, and the failure should be the same.

## raft-kv-store

[raft-kv-store](https://github.com/mananbatraa/raft-kv-store) at `023ab58`, tested by [`targets/raftkv`](../targets/raftkv/target.go). All three are in the write-ahead log
(`raft/wal.go`), all three need a power failure, and [raft-kv-store#1](https://github.com/mananbatraa/raft-kv-store/pull/1) fixes them. The correct version of the target
[remedies](../guests/raftkv/mend/mend.go) them from outside until a version with the fixes is in `go.mod`; each `-bug found-...` leaves out one remedy.

Without any of the remedies, 20 of 80 seeds fail. With the fixes in raft-kv-store and still no remedy, none of 300 seeds loses anything. One of them failed another check, because
a client got no answer in the 2 s after healing. The trace shows why: a disk took 0.8 s for a sync that it had begun before, the election came after that, and the client was
just in its longest pause. That was a deadline of the harness, which is now 3 s, and no mistake of raft-kv-store.

### 1. A new log can vanish (`found-dir-sync`)

| | |
|---|---|
| Seen as | "storage keeps what it has confirmed": after a restart, no term, no vote and no log |
| Seed | 7: 35 faults, 24 operations |
| Smallest run | [one power failure](findings/raftkv-found-dir-sync.json) of one node at 490 ms, no operation of a client |
| Consequence | the node votes a second time in the same term, and forgets acknowledged entries. If that happens to a majority, committed data is gone |

`NewFileStorage` creates the file `wal` and syncs it, but not the folder that it is in. The content is durable, the name is not. Until the first snapshot, which renames another file into
place and does sync the folder, a power failure can take away everything.

**Fix.** Sync the folder when the storage is opened.

### 2. What is read is taken for durable (`found-log-sync`)

| | |
|---|---|
| Seen as | "storage keeps what it has confirmed": after a restart the term, the vote or the log are older than what the node had started with before |
| Seed | 62: 29 faults, 23 operations |
| Smallest run | [a kill of one node at 1.679 s, a power failure at 2.284 s, and two slow links](findings/raftkv-found-log-sync.json) |
| Consequence | a node acts on a vote and on entries because it finds them in its log, and then loses them. In the smallest run it is a vote, so it can vote twice in one term |

A process writes a record and is killed before the sync. The machine goes on, so the record is in the page cache, and the next process finds it. Nothing tells it that the record is not on the
disk. It counts the entries as stored, and the next power failure takes them back. It takes a kill and then a crash before the next sync, which is why the fault generator
lets a crash follow soon after another one (`Aftershocks`).

**Fix.** Sync the log after it was replayed and before anything acts on it.

### 3. A node that does not start again (`found-zero-tail`)

| | |
|---|---|
| Seen as | `panic: raft: corrupt storage: wal offset 1397: bad record length 0` |
| Seed | 27: 20 faults, 50 operations |
| Smallest run | [three crashes, duplicated packets, 15 operations](findings/raftkv-found-zero-tail.json) |
| Consequence | after an ordinary power failure somebody has to repair the node by hand |

When the power fails during a write, the file may have its new size while the new sectors were not written, and those read as zeros. The log took a record that ends early or has a wrong checksum for a
torn write, but only at the very end of the file, and zeros in the header looked like a record of length 0 with more behind it: damage.

**Fix.** Every write is synced before the next one begins, so a torn one is the last. An unreadable record therefore is a torn write exactly if no intact record follows it. The same rule
closes a gap on the other side: a damaged length that pointed behind the end of the file made the log drop all records after it without a word, and is now reported as corruption.
