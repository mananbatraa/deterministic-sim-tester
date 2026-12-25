# Findings

What `dst` has found in real projects. All of it was unknown before.

A seed belongs to the version of Go that compiles the programs. The seeds here are from Go 1.27.5; with another version, `dst sweep` finds the same mistakes with other seeds. The smallest runs were found by `dst shrink`, which also
tries other seeds. The files in [findings/](findings) have the small runs, for `GOTOOLCHAIN=go1.27.5 dst replay FILE`. "Another execution" is the normal answer after any change to the programs, and the failure should be the same.
[A test](../targets/findings/findings_test.go) replays all of them with that version.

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
partition the writes of one side. What follows goes further than that. [distributed-cache#1](https://github.com/mananbatraa/distributed-cache/pull/1) fixes 1 to 4, and
[distributed-cache#2](https://github.com/mananbatraa/distributed-cache/pull/2), which builds on it, the rest. The target uses the code of the second one, `-bug published` the code from before both, and `-bug restarts` the code
between them.

Of 90 seeds, 16 failed with the published code, all in the first way below, before the harness had shutdowns. The ways 2 to 4 were behind it: they showed up while the fixes were tried out.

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

### 5. A planned restart throws the only copy away

The README of distributed-cache promises that a node that is shut down hands over its keys or its shard first. So the harness shuts nodes down as an operator does for an update: SIGTERM, some time to finish, and a new start, often one node
after the other through the whole cluster. With such restarts and links that are up to 200 ms slower, and nothing else, 8 of 100 seeds fail: five in this way and three in the next one.

| | |
|---|---|
| Seen as | "a shutdown loses nothing": a confirmed value that nobody deletes is in no node any more, although no node has crashed |
| Seed | 3036 (also 3052, 3054, 3075, 3089) with `-kinds "shutdown,slow links"` |
| Smallest run | [three shutdowns and one write](findings/dcache-restarts.json) |
| Consequence | an update of the cluster, one node after the other, can lose a shard |

In the smallest run the primary n0 and the replica n1 restart within a few milliseconds, and are empty afterwards. The other replica, n2, has the only copy. It refuses to follow the empty n0, as it should since the fix of the first finding, and is about to
take over. Then it gets its own SIGTERM. It is only a replica, so it says goodbye and ends.

**Fix.** Whoever leaves makes sure that somebody else has everything. A replica without a primary takes over first, if it has the last copy. A primary takes no more writes, and waits until a replica has every byte. If none gets there in
half of the time that is left, the primary moves its keys to other shards.

### 6. A primary that leaves takes its newest writes back

| | |
|---|---|
| Seen as | "a replaced value does not come back" |
| Seeds | 3025, 3046 and 3083 with `-kinds "shutdown,slow links"` |
| Smallest run | the restarts of n4 and n3, one after the other, with 113 operations; the search for a smaller one was cut short, so there is no file |
| Consequence | as in 3: clients read a value again that was replaced, without any crash |

A primary said goodbye without looking whether a replica could follow. In seed 3025 its replica n4 had started 65 ms before. The shard left the ring, and another one accepted a new value for `hot.0`. When the first one was back, n4 took over with the
old value, and the new one was dropped, because a moved key does not replace an existing one.

**Fix.** The same: the replica gets the role, together with everything that the primary has, before the primary leaves.

### 7. Smaller ones on the same way

These showed up in traces of slow links with shutdowns, and in the new tests of distributed-cache, each of which ran hundreds of times:

- A primary without a replica gave up after the first failed attempt to move its keys away. A connection from before the other node had restarted was enough (seed 1055).
- Two nodes that disagreed about the owner of a key could send it to each other at the same time, and both deleted it. Now only the owner accepts a key.
- The rebalancer of a primary that had just handed over its role moved keys to its successor and deleted them. The successor was still copying, and deleted them, too.
- A replica copied what was left on a primary that was moving its keys away, and took that for the whole keyspace.
- A replica that had lost its link a few times waited up to 5 s before every later attempt, even if it had been in sync for a long time in between.
- A connection that was accepted while the server closed kept the shutdown waiting.

Not fixed, because it needs a different design: the nodes have no consensus about who is there. If somebody restarts a node before all others have heard that the last one is back, keys can still be lost. The same is true if
all nodes of a shard are stopped at once.

### What the fixes got wrong at first

The first version of the pull request passed its own tests and 499 of 500 seeds. The seeds that failed, here and later, led to four more changes: how a replica notices that it has seen a primary (seed 1492), the case of seed 5253 above, 
a restarted primary that confirmed writes for half a second before it stepped down, which then were lost (seed 5206), and a partition between a restarted primary and its only replica, in which both took over in the same epoch and the empty one won because of its
name (seed 38). A primary now asks the others before it answers anybody, and a replica with a complete copy takes over in a higher epoch than one without. These seeds belong to code that is not published, so they cannot be replayed.
With the final version of that pull request, 700 fresh seeds pass, and with the second one 350 more, now with shutdowns.
