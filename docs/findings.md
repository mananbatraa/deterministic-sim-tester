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

## distributed-cache

[distributed-cache](https://github.com/mananbatraa/distributed-cache) at `3fd73de`, tested by [`targets/dcache`](../targets/dcache/target.go). A cache may forget, and its README says when: a crash can take the last writes along, and a
partition the writes of one side. What follows goes further than that. [distributed-cache#1](https://github.com/mananbatraa/distributed-cache/pull/1) fixes all of it. The target uses the code of that pull request, and
`-bug published` the code from before.

Of 90 seeds, 16 fail with the published code, all in the first way below. The other ways were behind it: they showed up while the fixes were tried out.

### 1. An empty primary empties its replicas

| | |
|---|---|
| Seen as | "the last copy of a key is not thrown away": all nodes of a shard had the key, nobody deleted it, and now nobody has it |
| Seed | 12: 5 faults, 147 operations (also 2, 14, 17, 18, 26, 38, 48, 50, 53 and more) |
| Smallest run | [one restart of the primary that takes 1 ms, 3 operations](findings/dcache-published.json) |
| Consequence | the shard loses everything, although each of its replicas had a complete copy. An ordinary restart of a process is enough |

A node is dead after 3 s of silence. A primary that comes back sooner has the role it was started with, the same epoch as before, and nothing in memory. For the cluster nothing has happened, so its replicas connect
again. They ask to continue the old history, the new process does not know that one, and answers with a full copy of what it has: nothing.

**Fix.** A replica remembers which primary, in which epoch, its data is from. It refuses a full copy from the same primary in the same epoch with another history, and gossips what it has. The primary
steps down when it sees that, and the replica takes over, as after a crash.

### 2. A deposed primary deletes from its copy

| | |
|---|---|
| Seen as | "replicas have what their primary has": a replica lacks keys for good |
| Shown by | a trace of seed 26 with an earlier version of the harness, and a test in distributed-cache |
| Consequence | the replica is incomplete without knowing it, and the keys are gone when it takes over |

When the ring changes, a primary moves the keys that it does not own any more to their owner, and deletes them when that has confirmed. If the node loses its role during the wait, it copies everything from the new primary, and then the
deletes of the old move hit the new copy.

**Fix.** Delete only while the node is still a primary, and do not let the role change in the middle.

### 3. A write during the failover loses against an older one

| | |
|---|---|
| Seen as | "a replaced value does not come back": a client reads a value although a later write was confirmed |
| Shown by | a test in distributed-cache that fails with the old code; seed 5253 with a first version of the fix |
| Consequence | confirmed writes vanish, although neither the node that confirmed them nor the network had any trouble |

While a shard has no primary it is not on the ring, so its keys belong to other shards, which accept writes for them. When the replica takes over, it still has the old values. The other shard gives its keys back, but a
moved key never replaces an existing one, and the new value is dropped.

**Fix.** The shard stays on the ring as long as a replica can take over, and its keys answer `CLUSTERDOWN` until then. The first version of the fix asked for a replica with a complete copy. In seed 5253 the one that
took over was a former primary that had not copied anything yet, but still had its old values.

### 4. A shard without a primary

| | |
|---|---|
| Seen as | "one cluster after healing": no primary 13 s after the last fault |
| Seeds | 1014, 1031, 1077, 1123 and 1492 with earlier versions of the fix for the first mistake, which makes it more likely. Never seen in the published version, only by reading |
| Consequence | the replicas wait for each other until somebody restarts one of them |

All replicas agree on who takes over: the one that is furthest, and with equal progress the one with the lowest name. But a replica that has just started and has not seen a primary yet never takes over. If the choice falls on that one, nobody does.

**Fix.** Replicas gossip that they are still joining, and are then chosen last.

### What the fixes got wrong at first

The first version of the pull request passed its own tests and 499 of 500 seeds. The seeds that failed, here and later, led to four more changes: how a replica notices that it has seen a primary (seed 1492), the case of seed 5253 above, 
a restarted primary that confirmed writes for half a second before it stepped down, which then were lost (seed 5206), and a partition between a restarted primary and its only replica, in which both took over in the same epoch and the empty one won because of its
name (seed 38). A primary now asks the others before it answers anybody, and a replica with a complete copy takes over in a higher epoch than one without. These seeds belong to code that is not published, so they cannot be replayed.
With the final version, 700 fresh seeds pass.
