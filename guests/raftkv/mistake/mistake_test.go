package mistake

import (
	"math"
	"testing"
	"time"

	"github.com/mananbatraa/raft-kv-store/client"
	"github.com/mananbatraa/raft-kv-store/kv"
	"github.com/mananbatraa/raft-kv-store/raft"
)

func load(t *testing.T, s raft.Storage) (raft.HardState, int) {
	t.Helper()
	state, entries, _, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	return state, len(entries)
}

func TestStorage(t *testing.T) {
	disk := raft.NewMemoryStorage()
	if s := Storage("", disk); s != disk {
		t.Error("the correct version has another storage")
	}

	s := Storage(ForgetVote, disk)
	if err := s.SetHardState(raft.HardState{Term: 3, VotedFor: "n1"}); err != nil {
		t.Fatal(err)
	}
	if state, _ := load(t, disk); state.Term != 0 {
		t.Errorf("forget-vote has stored %+v", state)
	}

	s = Storage(AckEarly, disk)
	for i := uint64(1); i <= 2; i++ {
		if err := s.Append([]raft.Entry{{Index: i, Term: 1}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, n := load(t, disk); n != 0 {
		t.Errorf("ack-early has stored %d entries at once", n)
	}
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(AckDelay) {
		if _, n := load(t, disk); n == 3 { // with the one at the beginning
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the entries never got to the disk")
		}
	}

	// Other writes do not overtake the entries, and a snapshot replaces them.
	if err := s.Append([]raft.Entry{{Index: 3, Term: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetHardState(raft.HardState{Term: 5}); err != nil {
		t.Fatal(err)
	}
	if state, n := load(t, disk); state.Term != 5 || n != 4 {
		t.Errorf("term %d, %d entries", state.Term, n)
	}
	if err := s.Append([]raft.Entry{{Index: 4, Term: 1}}); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveSnapshot(nil, raft.HardState{Term: 5}, []raft.Entry{{Index: 4, Term: 1}}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(2 * AckDelay)
	if _, n := load(t, disk); n != 1 {
		t.Errorf("%d entries after the snapshot", n)
	}
}

type voter struct {
	raft.Handler
	asked *raft.RequestVoteArgs
}

func (v *voter) HandleRequestVote(args *raft.RequestVoteArgs) *raft.RequestVoteReply {
	v.asked = args
	return &raft.RequestVoteReply{}
}

func TestHandler(t *testing.T) {
	v := &voter{}
	args := &raft.RequestVoteArgs{Term: 4, LastLogIndex: 1}
	Handler("", v).HandleRequestVote(args)
	if v.asked != args {
		t.Error("the correct version changes the request")
	}
	Handler(AnyLog, v).HandleRequestVote(args)
	if v.asked.Term != 4 || v.asked.LastLogIndex != math.MaxUint64 || args.LastLogIndex != 1 {
		t.Errorf("asked %+v, given %+v", v.asked, args)
	}
}

func TestSettings(t *testing.T) {
	for _, tt := range []struct {
		name          string
		first, prefer bool
		sessions      int
		timeout       time.Duration
		reads         client.Consistency
	}{
		{"", true, false, 0, 0, client.LogRead},
		{OneSession, false, false, 1, 0, client.LogRead},
		{UnevenTimeouts, true, true, 0, 1500 * time.Millisecond, client.Lease},
		{UnevenTimeouts, false, true, 0, 0, client.Lease},
		{StaleReads, true, false, 0, 0, client.Stale},
	} {
		var cfg kv.Config
		prefer := Config(tt.name, tt.first, &cfg)
		if prefer != tt.prefer || cfg.MaxSessions != tt.sessions || cfg.Raft.ElectionTimeout != tt.timeout {
			t.Errorf("%q: %v, %+v", tt.name, prefer, cfg)
		}
		if got := Consistency(tt.name, client.LogRead); got != tt.reads {
			t.Errorf("%q reads %q", tt.name, got)
		}
	}
}
