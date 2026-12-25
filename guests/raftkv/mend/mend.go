// Package mend opens the storage of raft-kv-store with a remedy for each mistake that the simulator has
// found in it (docs/findings.md). It works from the outside, so that the code under test stays as
// it was published, and leaving out one remedy shows the mistake again.
package mend

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/mananbatraa/raft-kv-store/raft"
)

// Names of the mistakes in raft-kv-store.
const (
	// DirSync: a new log is synced, but not the directory that it is in. A power failure before the
	// first snapshot can take away the whole log.
	DirSync = "found-dir-sync"
	// LogSync: what is in the log at the start is taken for durable, although the process may have died
	// before the sync while the machine went on.
	LogSync = "found-log-sync"
	// ZeroTail: a power failure during a write can leave a file that has grown but reads as zeros where
	// the new record should be. That is taken for damage, and the node refuses to start.
	ZeroTail = "found-zero-tail"
)

const (
	logName    = "wal"
	headerSize = 8 // of a record: its length and a checksum, 32 bits each
)

// Open opens the storage in dir. leave names the mistake that is not remedied; empty means none.
func Open(dir, leave string) (*raft.FileStorage, error) {
	name := filepath.Join(dir, logName)
	if leave != ZeroTail {
		if err := cutZeros(name); err != nil {
			return nil, fmt.Errorf("mend: %w", err)
		}
	}
	files, err := raft.NewFileStorage(dir)
	if err != nil {
		return nil, err
	}
	if leave != LogSync {
		err = syncPath(name)
	}
	if leave != DirSync {
		err = errors.Join(err, syncPath(dir))
	}
	if err != nil {
		return nil, errors.Join(fmt.Errorf("mend: %w", err), files.Close())
	}
	return files, nil
}

// cutZeros cuts off the log at the first record that has the length zero, which no real one has. Such a
// record was being written when the power failed, and nothing was written after it.
func cutZeros(name string) error {
	log, err := os.ReadFile(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for at := 0; len(log)-at >= headerSize; {
		size := int(binary.LittleEndian.Uint32(log[at:]))
		if size == 0 {
			return os.Truncate(name, int64(at))
		}
		if size > len(log)-at-headerSize {
			return nil // cut short, which package raft takes care of
		}
		at += headerSize + size
	}
	return nil
}

// syncPath syncs a file or a directory. Any descriptor will do, not only the one that has written.
func syncPath(name string) error {
	f, err := os.Open(name)
	if err != nil {
		return err
	}
	return errors.Join(f.Sync(), f.Close())
}
