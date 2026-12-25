package witness

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/mananbatraa/raft-kv-store/raft"
)

// peer answers every message, and refuses to store anything if it has an error.
type peer struct {
	raft.Transport
	raft.Handler
	raft.Storage
	granted bool
	err     error
}

func (p peer) RequestVote(context.Context, string, *raft.RequestVoteArgs) (*raft.RequestVoteReply, error) {
	return &raft.RequestVoteReply{VoteGranted: p.granted}, p.err
}

func (p peer) AppendEntries(context.Context, string, *raft.AppendEntriesArgs) (*raft.AppendEntriesReply, error) {
	return &raft.AppendEntriesReply{}, p.err
}

func (p peer) InstallSnapshot(context.Context, string, *raft.InstallSnapshotArgs) (*raft.InstallSnapshotReply, error) {
	return &raft.InstallSnapshotReply{}, p.err
}

func (p peer) HandleRequestVote(*raft.RequestVoteArgs) *raft.RequestVoteReply {
	return &raft.RequestVoteReply{VoteGranted: p.granted}
}

func (p peer) SetHardState(raft.HardState) error { return p.err }

func record(reports *[]Report) Func { return func(r Report) { *reports = append(*reports, r) } }

func check(t *testing.T, got, want []Report) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestMessages(t *testing.T) {
	ctx := context.Background()
	var got []Report
	tr := NewTransport(peer{}, record(&got))
	first, second := raft.Entry{Index: 3, Term: 2, Data: []byte("a")}, raft.Entry{Index: 4, Term: 2, Type: raft.EntryNoop}
	calls := []func() error{
		func() error {
			_, err := tr.RequestVote(ctx, "n1", &raft.RequestVoteArgs{Term: 2, CandidateID: "n0", PreVote: true})
			return err
		},
		func() error {
			_, err := tr.RequestVote(ctx, "n1", &raft.RequestVoteArgs{Term: 2, CandidateID: "n0"})
			return err
		},
		func() error {
			_, err := tr.AppendEntries(ctx, "n1", &raft.AppendEntriesArgs{
				Term: 2, PrevLogIndex: 2, PrevLogTerm: 1, LeaderCommit: 3, Entries: []raft.Entry{first, second},
			})
			return err
		},
		func() error {
			_, err := tr.InstallSnapshot(ctx, "n1", &raft.InstallSnapshotArgs{Term: 2, LastIncludedIndex: 9, LastIncludedTerm: 1})
			return err
		},
	}
	for _, call := range calls {
		if err := call(); err != nil {
			t.Error(err)
		}
	}
	h := NewHandler(peer{granted: true}, record(&got))
	h.HandleRequestVote(&raft.RequestVoteArgs{Term: 3, CandidateID: "n2", PreVote: true})
	h.HandleRequestVote(&raft.RequestVoteArgs{Term: 3, CandidateID: "n2"})
	NewHandler(peer{}, record(&got)).HandleRequestVote(&raft.RequestVoteArgs{Term: 4, CandidateID: "n2"}) // refused
	digests := entries([]raft.Entry{first, second})
	check(t, got, []Report{
		{Kind: Vote, Term: 2, Candidate: "n0"},
		{Kind: Lead, Term: 2, Commit: 3, Log: []Entry{{Index: 2, Term: 1}, digests[0], digests[1]}},
		{Kind: Lead, Term: 2, Commit: 9, Log: []Entry{{Index: 9, Term: 1}}},
		{Kind: Vote, Term: 3, Candidate: "n2"},
	})
}

func TestDigestsTellEntriesApart(t *testing.T) {
	list := entries([]raft.Entry{
		{Data: []byte("a")}, {Data: []byte("b")}, {}, {Type: raft.EntryNoop}, {Data: []byte{}},
	})
	seen := map[string]bool{}
	for _, e := range list[:4] {
		if len(e.Digest) != 16 || seen[e.Digest] {
			t.Errorf("digest %q", e.Digest)
		}
		seen[e.Digest] = true
	}
	if list[2] != list[4] {
		t.Error("no data and empty data are the same after they were stored")
	}
}

// The witness sees the same after a restart as it saw being stored, with the real storage and a real node,
// which writes the format of the snapshots.
func TestStorage(t *testing.T) {
	dir := t.TempDir()
	var got []Report
	open := func() (*Storage, *raft.FileStorage) {
		files, err := raft.NewFileStorage(dir)
		if err != nil {
			t.Fatal(err)
		}
		return NewStorage(files, record(&got)), files
	}
	s, files := open()
	apply := make(chan raft.ApplyMsg, 10)
	n, err := raft.NewNode(raft.Config{ID: "n0", Peers: []string{"n0"}, Transport: peer{}, Storage: s, ApplyCh: apply})
	if err != nil {
		t.Fatal(err)
	}
	for m := range apply {
		if m.Type != raft.EntryNoop {
			break
		}
		if _, _, err := n.Propose([]byte("x")); err != nil {
			t.Fatal(err)
		}
	}
	if err := n.Snapshot(1, []byte("state")); err != nil {
		t.Fatal(err)
	}
	n.Stop()
	if err := files.Close(); err != nil {
		t.Fatal(err)
	}
	digests := entries([]raft.Entry{{Index: 1, Term: 1, Type: raft.EntryNoop}, {Index: 2, Term: 1, Data: []byte("x")}})
	stored := Report{
		Kind: SaveSnapshot, Term: 1, Vote: "n0", Log: []Entry{{Index: 1, Term: 1}, digests[1]}, Snapshot: Entry{Index: 1, Term: 1},
	}
	check(t, got, []Report{
		{Kind: Boot, Log: []Entry{}},
		{Kind: SaveState, Term: 1, Vote: "n0"}, {Kind: Saved},
		{Kind: SaveLog, Log: digests[:1]}, {Kind: Saved},
		{Kind: SaveLog, Log: digests[1:]}, {Kind: Saved},
		stored, {Kind: Saved},
	})

	got = nil
	s, files = open()
	if _, _, _, err := s.Load(); err != nil {
		t.Fatal(err)
	}
	stored.Kind = Boot
	check(t, got, []Report{stored})
	if err := files.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestWhatFailsIsNotConfirmed(t *testing.T) {
	var got []Report
	s := NewStorage(peer{err: errors.New("no")}, record(&got))
	if err := s.SetHardState(raft.HardState{Term: 1}); err == nil {
		t.Error("no error")
	}
	check(t, got, []Report{{Kind: SaveState, Term: 1}})

	got = nil
	if err := s.SaveSnapshot([]byte("not a snapshot of raft"), raft.HardState{}, nil); err == nil || len(got) > 0 {
		t.Errorf("%v, reports %v", err, got)
	}
	bad := raft.NewMemoryStorage()
	if err := bad.SaveSnapshot([]byte("not a snapshot of raft"), raft.HardState{}, nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := NewStorage(bad, record(&got)).Load(); err == nil || len(got) > 0 {
		t.Errorf("%v, reports %v", err, got)
	}
}
