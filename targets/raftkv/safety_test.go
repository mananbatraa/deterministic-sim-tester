package raftkv

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/guests/raftkv/witness"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// e is an entry whose content follows from its position, as in every correct run.
func e(index, term uint64) witness.Entry {
	return witness.Entry{Index: index, Term: term, Digest: position{index, term}.String()}
}

// pos is the position of an entry without its content.
func pos(index, term uint64) witness.Entry { return witness.Entry{Index: index, Term: term} }

type step struct {
	node sim.NodeID
	r    witness.Report
}

func lead(node sim.NodeID, term, commit uint64, log ...witness.Entry) step {
	return step{node, witness.Report{Kind: witness.Lead, Term: term, Commit: commit, Log: log}}
}

func vote(node sim.NodeID, term uint64, candidate string) step {
	return step{node, witness.Report{Kind: witness.Vote, Term: term, Candidate: candidate}}
}

func boot(node sim.NodeID, term uint64, vote string, snapshot witness.Entry, log ...witness.Entry) step {
	return step{node, witness.Report{Kind: witness.Boot, Term: term, Vote: vote, Log: log, Snapshot: snapshot}}
}

func saveLog(node sim.NodeID, log ...witness.Entry) step {
	return step{node, witness.Report{Kind: witness.SaveLog, Log: log}}
}

func saveState(node sim.NodeID, term uint64, vote string) step {
	return step{node, witness.Report{Kind: witness.SaveState, Term: term, Vote: vote}}
}

func saveSnapshot(node sim.NodeID, term uint64, vote string, snapshot witness.Entry, log ...witness.Entry) step {
	return step{node, witness.Report{Kind: witness.SaveSnapshot, Term: term, Vote: vote, Log: log, Snapshot: snapshot}}
}

func saved(node sim.NodeID) step { return step{node, witness.Report{Kind: witness.Saved}} }

// on stores entries on some nodes.
func on(nodes []sim.NodeID, log ...witness.Entry) []step {
	var steps []step
	for _, n := range nodes {
		steps = append(steps, saveLog(n, log...), saved(n))
	}
	return steps
}

func TestSafety(t *testing.T) {
	var (
		none = pos(0, 0)
		all  = []sim.NodeID{0, 1, 2}
		two  = []sim.NodeID{0, 1}
	)
	// Entries 1 and 2 of term 1 are committed by node 0 and on the disks of nodes 0 and 1.
	base := append(on(two, e(1, 1), e(2, 1)), lead(0, 1, 2, none, e(1, 1), e(2, 1)))
	for _, tt := range []struct {
		name   string
		steps  []step
		broken string // the only invariant that is broken; empty if all is well
		text   string
	}{
		{"nothing wrong", base, "", ""},
		{"a leader repeats itself", append(slices.Clone(base), lead(0, 1, 2, pos(2, 1)), lead(0, 1, 1, none, e(1, 1))), "", ""},

		{"two leaders", []step{lead(0, 1, 0, none), lead(1, 1, 0, none)}, oneLeader, "leader of term 1 was n0 and is now n1"},
		{"leaders of two terms", []step{lead(0, 1, 0, none), lead(1, 2, 0, none), lead(0, 1, 0, none)}, "", ""},

		{"two votes", []step{vote(2, 4, "n0"), vote(2, 4, "n1")}, oneVote, "vote of n2 in term 4 was n0 and is now n1"},
		{"the same vote again", []step{vote(2, 4, "n0"), vote(2, 4, "n0"), vote(1, 4, "n1"), vote(2, 5, "n1")}, "", ""},

		{"other content", []step{lead(0, 1, 0, none, e(1, 1)), lead(0, 1, 0, none, witness.Entry{Index: 1, Term: 1, Digest: "?"})}, logMatching, "entry 1 of term 1"},
		{"other content on a disk", append([]step{lead(0, 1, 0, none, e(1, 1))}, on(two, witness.Entry{Index: 1, Term: 1, Digest: "?"})...), logMatching, "entry 1 of term 1"},
		{"another entry before it", []step{lead(0, 3, 0, pos(1, 1), e(2, 3)), lead(0, 3, 0, pos(1, 2), e(2, 3))}, logMatching, "entry 2 of term 3 was 1 and is now 2"},

		{"a later leader lacks an entry", append(slices.Clone(base), lead(2, 2, 0, pos(1, 1), e(2, 2))), complete,
			"the leader of term 2 has entry 2 of term 2, but entry 2 of term 1 was committed in term 1"},
		{"a later leader lacks everything", append(slices.Clone(base), lead(2, 2, 0, none, e(1, 2), e(2, 2), e(3, 2))), complete, "has entry 2 of term 2"},
		{"it shows with the first entry", append(slices.Clone(base), lead(2, 2, 0, none, e(1, 2))), complete, "has entry 1 of term 2"},
		{"the same leader has another one", append(on(two, e(1, 2)), lead(0, 2, 1, none, e(1, 2)), lead(0, 2, 0, none, e(1, 1))), complete, "has entry 1 of term 1"},
		{"a later leader has it", append(slices.Clone(base), lead(1, 2, 2, pos(2, 1), e(3, 2))), "", ""},
		// An old leader does not know yet that another one has replaced its entries.
		{"an earlier leader lacks an entry", slices.Concat(
			[]step{lead(0, 1, 0, none, e(1, 1))}, on([]sim.NodeID{1, 2}, e(1, 2)), []step{lead(1, 2, 1, none, e(1, 2)), lead(0, 1, 0, none, e(1, 1), e(2, 1))},
		), "", ""},
		// Term 3 repeats that entry 1 is committed; term 2 knows it, too, and that counts from then on.
		{"committed earlier than it seemed", slices.Concat(
			on(two, e(1, 1)), []step{lead(0, 3, 1, none, e(1, 1)), lead(1, 1, 1, none, e(1, 1)), lead(2, 2, 0, none, e(1, 2))},
		), complete, "committed in term 1"},

		{"committed twice", slices.Concat(
			on(two, e(1, 2)), []step{lead(1, 2, 1, none, e(1, 2))}, on(two, e(1, 1)), []step{lead(0, 1, 1, none, e(1, 1))},
		), committed, "the leader of term 1 calls entry 1 of term 1 committed, but entry 1 of term 2 was committed in term 2"},

		{"committed too early", append(on([]sim.NodeID{0}, e(1, 1)), lead(0, 1, 1, none, e(1, 1))), onQuorum, "entry 1 of term 1 is committed, but only [n0] have it"},
		{"not confirmed yet", append(on([]sim.NodeID{0}, e(1, 1)), saveLog(1, e(1, 1)), lead(0, 1, 1, none, e(1, 1))), onQuorum, "only [n0]"},
		{"another entry on the disk", append(slices.Concat(on([]sim.NodeID{0}, e(1, 2)), on([]sim.NodeID{1}, e(1, 1))), lead(0, 2, 1, none, e(1, 2))), onQuorum, "only [n0]"},
		{"in snapshots", []step{
			saveSnapshot(0, 1, "", pos(5, 1), pos(5, 1)), saved(0), saveSnapshot(1, 1, "", pos(6, 1), pos(6, 1)), saved(1),
			saveLog(2, e(1, 1), e(2, 1), e(3, 1), e(4, 1), e(5, 1)), lead(0, 1, 5, none, e(1, 1), e(2, 1), e(3, 1), e(4, 1), e(5, 1)),
		}, "", ""},
		{"more is committed than the message has", append(on(two, e(1, 1)), lead(0, 1, 9, none, e(1, 1))), "", ""},

		{"an empty start", []step{boot(0, 0, "", none), boot(0, 0, "", none, none)}, "", ""},
		{"all is there after a restart", append(on(all, e(1, 1), e(2, 1)), boot(1, 0, "", none, none, e(1, 1), e(2, 1))), "", ""},
		{"an entry is lost", append(on(all, e(1, 1), e(2, 1)), boot(1, 0, "", none, none, e(1, 1))), durable, "a log from entry 0 of term 0 to entry 1 of term 1"},
		{"the log is lost", append(on(all, e(1, 1)), boot(1, 0, "", none)), durable, "before it had"},
		{"a vote is lost", []step{saveState(0, 3, "n1"), saved(0), boot(0, 3, "", none)}, durable, `vote ""`},
		{"a term is lost", []step{saveState(0, 3, "n1"), saved(0), boot(0, 2, "n1", none)}, durable, "term 2"},
		{"lost while it was written", []step{saveState(0, 3, "n1"), boot(0, 0, "", none)}, "", ""},
		{"kept before it was confirmed", []step{saveState(0, 3, "n1"), boot(0, 3, "n1", none)}, "", ""},
		{"found once, then lost", []step{saveState(0, 3, "n1"), boot(0, 3, "n1", none), boot(0, 0, "", none)}, durable, "term 0"},
		{"an entry appears", []step{saveState(0, 3, "n1"), saved(0), boot(0, 3, "n1", none, none, e(1, 1))}, durable, "entry 1"},
		{"written over", append(slices.Concat(on(two, e(1, 1), e(2, 1), e(3, 1)), on(two, e(2, 2))), boot(0, 0, "", none, none, e(1, 1), e(2, 2))), "", ""},
		{"not written over", append(slices.Concat(on(two, e(1, 1), e(2, 1), e(3, 1)), on(two, e(2, 2))), boot(0, 0, "", none, none, e(1, 1), e(2, 2), e(3, 1))), durable, "to entry 3 of term 1"},
		{"a gap", append(on(two, e(1, 1)), saveLog(0, e(3, 1))), durable, "from 3 on were stored after a log that ends at 1"},
		{"two writes at once", []step{saveState(0, 1, ""), saveState(0, 2, "")}, durable, "two writes"},
		{"only the snapshot is new", append(on(all, e(1, 1), e(2, 1)), saveSnapshot(0, 1, "", pos(1, 1), pos(1, 1), e(2, 1)),
			boot(0, 0, "", pos(1, 1), none, e(1, 1), e(2, 1))), "", ""},
		{"only the log is new", append(on(all, e(1, 1), e(2, 1)), saveSnapshot(0, 1, "", pos(1, 1), pos(1, 1), e(2, 1)),
			boot(0, 1, "", none, pos(1, 1), e(2, 1))), durable, "a snapshot up to 0"},
		{"entries that a snapshot covers", append(on(all, e(1, 1), e(2, 1)), saveSnapshot(0, 1, "", pos(2, 1), pos(2, 1)), saved(0),
			saveLog(0, e(1, 1), e(2, 1)), saved(0), saveLog(0, e(2, 1), e(3, 1)), saved(0), boot(0, 1, "", pos(2, 1), pos(2, 1), e(3, 1))), "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := newSafety(3)
			for i, step := range tt.steps {
				if err := s.observe(step.node, step.r); err != nil {
					t.Fatalf("step %d: %v", i, err)
				}
			}
			switch names := slices.Sorted(maps.Keys(s.broken)); {
			case tt.broken == "" && len(names) > 0:
				t.Errorf("broken: %v", s.broken)
			case tt.broken != "" && !slices.Equal(names, []string{tt.broken}):
				t.Errorf("broken: %v, want %q", s.broken, tt.broken)
			case tt.broken != "" && !strings.Contains(s.broken[tt.broken].Error(), tt.text):
				t.Errorf("message %q, want one with %q", s.broken[tt.broken], tt.text)
			}
			if s.gaps > 0 && tt.broken == "" {
				t.Errorf("%d gaps", s.gaps)
			}
		})
	}
}

func TestSafetyRefusesNonsense(t *testing.T) {
	for _, st := range []step{
		{3, witness.Report{Kind: witness.Vote}}, {0, witness.Report{Kind: "?"}}, {0, witness.Report{Kind: witness.Saved}}, {0, witness.Report{Kind: witness.Lead}},
	} {
		if err := newSafety(3).observe(st.node, st.r); err == nil {
			t.Errorf("%+v is fine", st)
		}
	}
}

// Where a log is not known, nothing is claimed, but it is counted.
func TestGapsAreCounted(t *testing.T) {
	s := newSafety(3)
	st := lead(0, 1, 5, pos(5, 1))
	if err := s.observe(st.node, st.r); err != nil {
		t.Fatal(err)
	}
	if s.gaps == 0 || s.committedLen() != 0 || len(s.broken) > 0 {
		t.Errorf("%d gaps, %d committed, %v", s.gaps, s.committedLen(), s.broken)
	}
}

func TestCommitsAreFollowedBack(t *testing.T) {
	s := newSafety(3)
	steps := append(on([]sim.NodeID{0, 1, 2}, e(1, 1), e(2, 1)), on([]sim.NodeID{0, 1, 2}, e(3, 2))...)
	// The leader sends no entry, so what comes before the last one is known from the disks.
	steps = append(steps, lead(1, 2, 3, pos(3, 2)))
	for _, st := range steps {
		if err := s.observe(st.node, st.r); err != nil {
			t.Fatal(err)
		}
	}
	if want := []commit{{}, {1, 2}, {1, 2}, {2, 2}}; !slices.Equal(s.commits, want) || len(s.broken) > 0 {
		t.Errorf("commits %v, want %v; %v", s.commits, want, s.broken)
	}
}
