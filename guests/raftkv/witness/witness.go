// Package witness watches a node of raft-kv-store from the outside, at the interfaces that package
// raft has for its storage and its transport, and reports what happens there. The harness compares
// the reports of all nodes with the promises of Raft; see targets/raftkv.
//
// It changes nothing, and it is ordinary Go code that knows nothing of the simulator.
package witness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"fmt"

	"github.com/mananbatraa/raft-kv-store/raft"
)

// Kind says what a [Report] is about.
type Kind string

// Kinds of reports.
const (
	// Boot: the node has read its storage. Term, Vote, Log and Snapshot are what it
	// has found.
	Boot Kind = "boot"
	// SaveState: the node is about to store Term and Vote.
	SaveState Kind = "save-state"
	// SaveLog: the node is about to store the entries in Log, in place of all that it has from
	// the first of them on.
	SaveLog Kind = "save-log"
	// SaveSnapshot: the node is about to store a snapshot of everything up to Snapshot, together with
	// Term, Vote and Log, which replace the old ones.
	SaveSnapshot Kind = "save-snapshot"
	// Saved: the storage has confirmed the last of these.
	Saved Kind = "saved"
	// Vote: the node votes for Candidate in Term.
	Vote Kind = "vote"
	// Lead: the node, as the leader of Term, sends the entries in Log, which begins with the
	// position of the one before them. It says that everything up to Commit is committed.
	Lead Kind = "lead"
)

// Entry is an entry of a log without its data.
type Entry struct {
	Index, Term uint64
	// Digest stands for the type and the data. It is empty if only the position is
	// known.
	Digest string `json:",omitempty"`
}

// Report is something that a node did. Which fields are set depends on the kind.
type Report struct {
	Kind      Kind
	Term      uint64  `json:",omitempty"`
	Vote      string  `json:",omitempty"`
	Candidate string  `json:",omitempty"`
	Commit    uint64  `json:",omitempty"`
	Log       []Entry `json:",omitempty"`
	// Snapshot is the last entry that a snapshot covers.
	Snapshot Entry
}

// Func takes the reports of a node in the order in which things happen. It must not block, as it
// is called with locks of the node held.
type Func func(Report)

func entries(list []raft.Entry) []Entry {
	out := make([]Entry, len(list))
	for i, e := range list {
		sum := sha256.Sum256(append([]byte{byte(e.Type)}, e.Data...))
		out[i] = Entry{Index: e.Index, Term: e.Term, Digest: hex.EncodeToString(sum[:8])}
	}
	return out
}

// log is a log in the layout of raft.Storage, whose first entry is only a position.
func log(list []raft.Entry) []Entry {
	out := entries(list)
	if len(out) > 0 {
		out[0].Digest = ""
	}
	return out
}

// position reads which entries a snapshot covers. Package raft writes it as a gob with these fields.
func position(snapshot []byte) (Entry, error) {
	if len(snapshot) == 0 {
		return Entry{}, nil
	}
	var p struct{ Index, Term uint64 }
	if err := gob.NewDecoder(bytes.NewReader(snapshot)).Decode(&p); err != nil {
		return Entry{}, fmt.Errorf("witness: the snapshot has another format: %w", err)
	}
	return Entry{Index: p.Index, Term: p.Term}, nil
}

// Storage reports what goes into a storage and what comes out of it.
type Storage struct {
	raft.Storage
	report Func
}

// NewStorage returns a storage that passes everything on to s.
func NewStorage(s raft.Storage, report Func) *Storage { return &Storage{s, report} }

// Load implements raft.Storage.
func (s *Storage) Load() (raft.HardState, []raft.Entry, []byte, error) {
	state, list, snapshot, err := s.Storage.Load()
	if err != nil {
		return state, list, snapshot, err
	}
	covers, err := position(snapshot)
	if err != nil {
		return state, list, snapshot, err
	}
	s.report(Report{Kind: Boot, Term: state.Term, Vote: state.VotedFor, Log: log(list), Snapshot: covers})
	return state, list, snapshot, nil
}

func (s *Storage) save(r Report, write func() error) error {
	s.report(r)
	if err := write(); err != nil {
		return err
	}
	s.report(Report{Kind: Saved})
	return nil
}

// SetHardState implements raft.Storage.
func (s *Storage) SetHardState(state raft.HardState) error {
	return s.save(Report{Kind: SaveState, Term: state.Term, Vote: state.VotedFor}, func() error {
		return s.Storage.SetHardState(state)
	})
}

// Append implements raft.Storage.
func (s *Storage) Append(list []raft.Entry) error {
	return s.save(Report{Kind: SaveLog, Log: entries(list)}, func() error { return s.Storage.Append(list) })
}

// SaveSnapshot implements raft.Storage.
func (s *Storage) SaveSnapshot(snapshot []byte, state raft.HardState, list []raft.Entry) error {
	covers, err := position(snapshot)
	if err != nil {
		return err
	}
	return s.save(Report{Kind: SaveSnapshot, Term: state.Term, Vote: state.VotedFor, Log: log(list), Snapshot: covers}, func() error {
		return s.Storage.SaveSnapshot(snapshot, state, list)
	})
}

// Transport reports what a node says to others as a candidate and as a leader.
type Transport struct {
	raft.Transport
	report Func
}

// NewTransport returns a transport that sends everything with t.
func NewTransport(t raft.Transport, report Func) *Transport { return &Transport{t, report} }

// RequestVote implements raft.Transport. A candidate that asks for votes has given itself its own.
func (t *Transport) RequestVote(ctx context.Context, peer string, args *raft.RequestVoteArgs) (*raft.RequestVoteReply, error) {
	if !args.PreVote {
		t.report(Report{Kind: Vote, Term: args.Term, Candidate: args.CandidateID})
	}
	return t.Transport.RequestVote(ctx, peer, args)
}

// AppendEntries implements raft.Transport.
func (t *Transport) AppendEntries(ctx context.Context, peer string, args *raft.AppendEntriesArgs) (*raft.AppendEntriesReply, error) {
	before := Entry{Index: args.PrevLogIndex, Term: args.PrevLogTerm}
	t.report(Report{Kind: Lead, Term: args.Term, Commit: args.LeaderCommit, Log: append([]Entry{before}, entries(args.Entries)...)})
	return t.Transport.AppendEntries(ctx, peer, args)
}

// InstallSnapshot implements raft.Transport. What a snapshot covers is committed.
func (t *Transport) InstallSnapshot(ctx context.Context, peer string, args *raft.InstallSnapshotArgs) (*raft.InstallSnapshotReply, error) {
	last := Entry{Index: args.LastIncludedIndex, Term: args.LastIncludedTerm}
	t.report(Report{Kind: Lead, Term: args.Term, Commit: last.Index, Log: []Entry{last}})
	return t.Transport.InstallSnapshot(ctx, peer, args)
}

// Handler reports the votes that a node gives to others.
type Handler struct {
	raft.Handler
	report Func
}

// NewHandler returns a handler that leaves everything to h.
func NewHandler(h raft.Handler, report Func) *Handler { return &Handler{h, report} }

// HandleRequestVote implements raft.Handler.
func (h *Handler) HandleRequestVote(args *raft.RequestVoteArgs) *raft.RequestVoteReply {
	reply := h.Handler.HandleRequestVote(args)
	if reply.VoteGranted && !args.PreVote {
		h.report(Report{Kind: Vote, Term: args.Term, Candidate: args.CandidateID})
	}
	return reply
}
