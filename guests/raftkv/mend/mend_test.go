package mend

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/mananbatraa/raft-kv-store/raft"
)

// fill creates a storage with three entries and returns the content of its log.
func fill(t *testing.T, dir string) []byte {
	t.Helper()
	s, err := Open(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetHardState(raft.HardState{Term: 2, VotedFor: "n1"}); err != nil {
		t.Fatal(err)
	}
	for i := uint64(1); i <= 3; i++ {
		if err := s.Append([]raft.Entry{{Index: i, Term: 2, Data: []byte("some data")}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	log, err := os.ReadFile(filepath.Join(dir, logName))
	if err != nil {
		t.Fatal(err)
	}
	return log
}

// What a power failure can leave at the end of the log. The entries before it must all be there.
func TestZeroTail(t *testing.T) {
	for _, tt := range []struct {
		name string
		tail []byte
		// refused says that raft-kv-store does not start without the remedy. If this fails,
		// it was mended there, and package mend can go.
		refused bool
	}{
		{"nothing", nil, false},
		{"few zeros", make([]byte, 5), false},
		{"an empty header", make([]byte, headerSize), false},
		{"zeros", make([]byte, 40), true},
		{"a record without its beginning", append(make([]byte, 20), "the rest of it"...), true},
		{"a record without its end", []byte{40, 0, 0, 0, 1, 2, 3, 4, 5}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			log := append(fill(t, dir), tt.tail...)
			if err := os.WriteFile(filepath.Join(dir, logName), log, 0o600); err != nil {
				t.Fatal(err)
			}
			s, err := Open(dir, ZeroTail)
			if errors.Is(err, raft.ErrCorrupt) != tt.refused || !tt.refused && err != nil {
				t.Errorf("without the remedy: %v", err)
			}
			if err == nil {
				if err := s.Close(); err != nil {
					t.Error(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, logName), log, 0o600); err != nil {
				t.Fatal(err)
			}
			if s, err = Open(dir, ""); err != nil {
				t.Fatal(err)
			}
			state, entries, _, err := s.Load()
			if err != nil || state.Term != 2 || state.VotedFor != "n1" || len(entries) != 4 {
				t.Errorf("%+v, %d entries, %v", state, len(entries), err)
			}
			if err := s.Close(); err != nil {
				t.Error(err)
			}
		})
	}
}

// Damage in the middle is no torn write, and is still reported.
func TestDamageIsStillReported(t *testing.T) {
	dir := t.TempDir()
	log := fill(t, dir)
	log[len(log)/2] ^= 1
	if err := os.WriteFile(filepath.Join(dir, logName), log, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(dir, ""); !errors.Is(err, raft.ErrCorrupt) {
		t.Errorf("error = %v", err)
	}
}

func TestNoAccess(t *testing.T) {
	name := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(name, ""); err == nil {
		t.Error("a file is no folder")
	}
}
