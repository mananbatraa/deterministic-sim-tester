// Package disk simulates the disks of a cluster: what a file system promises
// after a power failure, and nothing more.
//
// A node uses its disk through [sim.Context.Disk]. Writes land in a page
// cache; [sim.Disk.Sync] makes the content of a file durable and
// [sim.Disk.SyncDir] the names of the files. When a node crashes, everything
// that was not durable is up for grabs:
//
//   - A file is made of sectors. Every sector with unsynced writes ends up in
//     any one of the states it went through since the last sync, chosen
//     independently. One large write can therefore be torn, and later writes can
//     survive when earlier ones are lost. A single sector is never torn.
//   - The size of the file is chosen the same way. A file can have grown
//     without its data having arrived; the missing part reads as zeros.
//   - Creations, renames and removals survive in order: some first part of them
//     happened, the rest did not. A file system journal behaves like that.
//
// [sim.Sim.Kill] ends only the process, and the page cache survives.
//
// # Faults
//
// A [Fault], added with [Disks.Inject] and removed with [Disks.Clear], makes
// disks slow, full or unreliable. Two of its effects deserve a warning. After a
// failed sync the unsynced data is gone for good: reads still see it until the
// next crash, but syncing again reports success without writing it, as on
// Linux. And with IgnoreSync the disk itself lies about having written the data,
// which no protocol can survive without help from other nodes.
//
// # Independence
//
// Writes, reads and syncs of a node each use a random stream of their own, with
// a fixed number of values per operation. What a crash or a failed sync leaves
// behind comes from a separate stream per crash. Removing one fault from a
// schedule leaves the luck of all other operations as it was.
package disk
