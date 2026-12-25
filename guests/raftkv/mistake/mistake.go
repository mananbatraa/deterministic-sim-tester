// Package mistake has the planted bugs of guests/raftkv. raft-kv-store itself is not touched: the
// mistakes are in the parts around it that everybody who runs Raft has to get right, such as the
// storage and the settings.
package mistake

import (
	"math"
	"sync"
	"time"

	"github.com/mananbatraa/raft-kv-store/client"
	"github.com/mananbatraa/raft-kv-store/kv"
	"github.com/mananbatraa/raft-kv-store/raft"
)

// Names of the mistakes. An empty name is the correct version.
const (
	// ForgetVote votes without storing the term and the vote. They get to the disk with the next
	// snapshot only.
	ForgetVote = "forget-vote"
	// AckEarly confirms entries of the log before they are written.
	AckEarly = "ack-early"
	// AnyLog votes for candidates without asking how complete their logs are.
	AnyLog = "any-log"
	// UnevenTimeouts gives the node that should lead a longer election timeout than the others. They
	// elect somebody else while it still trusts its lease, from which all clients read.
	UnevenTimeouts = "uneven-timeouts"
	// StaleReads has clients read from whatever node answers, without asking the leader.
	StaleReads = "stale-reads"
	// OneSession remembers the latest request of only one client.
	OneSession = "one-session"
)

// AckDelay is how long [AckEarly] keeps entries before it writes them.
const AckDelay = 30 * time.Millisecond

// Config puts a mistake into the settings of a node. first is true for one node of the cluster.
// The result says whether that node should lead whenever it can.
func Config(name string, first bool, cfg *kv.Config) (prefer bool) {
	switch name {
	case UnevenTimeouts:
		if first {
			cfg.Raft.ElectionTimeout = 5 * raft.DefaultElectionTimeout
		}
		return true
	case OneSession:
		cfg.MaxSessions = 1
	}
	return false
}

// Consistency returns how clients read that want the given consistency.
func Consistency(name string, want client.Consistency) client.Consistency {
	switch name {
	case StaleReads:
		return client.Stale
	case UnevenTimeouts:
		return client.Lease
	default:
		return want
	}
}

// Storage puts a mistake in front of a storage.
func Storage(name string, s raft.Storage) raft.Storage {
	switch name {
	case ForgetVote:
		return forgetful{s}
	case AckEarly:
		return &hasty{Storage: s}
	default:
		return s
	}
}

type forgetful struct{ raft.Storage }

func (forgetful) SetHardState(raft.HardState) error { return nil }

// hasty writes entries later, but in order.
type hasty struct {
	raft.Storage
	mu      sync.Mutex
	pending [][]raft.Entry
}

func (h *hasty) Append(entries []raft.Entry) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pending = append(h.pending, append([]raft.Entry(nil), entries...))
	if len(h.pending) == 1 {
		time.AfterFunc(AckDelay, func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			if err := h.write(); err != nil {
				panic(err) // nobody is left who could be told
			}
		})
	}
	return nil
}

func (h *hasty) write() error {
	pending := h.pending
	h.pending = nil
	for _, entries := range pending {
		if err := h.Storage.Append(entries); err != nil {
			return err
		}
	}
	return nil
}

func (h *hasty) SetHardState(state raft.HardState) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err := h.write(); err != nil {
		return err
	}
	return h.Storage.SetHardState(state)
}

func (h *hasty) SaveSnapshot(snapshot []byte, state raft.HardState, entries []raft.Entry) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pending = nil // entries has all of the log
	return h.Storage.SaveSnapshot(snapshot, state, entries)
}

// Handler puts a mistake in front of a node.
func Handler(name string, h raft.Handler) raft.Handler {
	if name == AnyLog {
		return credulous{h}
	}
	return h
}

type credulous struct{ raft.Handler }

func (c credulous) HandleRequestVote(args *raft.RequestVoteArgs) *raft.RequestVoteReply {
	best := *args
	best.LastLogIndex, best.LastLogTerm = math.MaxUint64, math.MaxUint64
	return c.Handler.HandleRequestVote(&best)
}
