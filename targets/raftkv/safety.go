package raftkv

import (
	"errors"
	"fmt"
	"slices"

	"github.com/mananbatraa/deterministic-sim-tester/guests/raftkv/witness"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// The invariants, by the names that failures have. The first five are those of the Raft paper
// (figure 3) and the rules that they rest on.
const (
	oneLeader   = "one leader per term"
	oneVote     = "one vote per term"
	logMatching = "logs match"
	complete    = "leaders have all committed entries"
	committed   = "committed entries never change"
	onQuorum    = "committed entries are on the disks of a majority"
	durable     = "storage keeps what it has confirmed"
)

var invariants = []string{oneLeader, oneVote, logMatching, complete, committed, onQuorum, durable}

// position identifies an entry: Raft promises that no two entries of a term share an index.
type position struct{ index, term uint64 }

func (p position) String() string { return fmt.Sprintf("entry %d of term %d", p.index, p.term) }

func at(e witness.Entry) position { return position{e.Index, e.Term} }

// ballot is a voter in a term.
type ballot struct {
	node sim.NodeID
	term uint64
}

func (b ballot) String() string { return fmt.Sprintf("the vote of %v in term %d", b.node, b.term) }

// term makes messages about terms readable.
type term uint64

func (t term) String() string { return fmt.Sprintf("the leader of term %d", uint64(t)) }

// commit is what is known about a committed index.
type commit struct {
	term uint64
	// by is the smallest term whose leader is known to have committed it. Leaders of later terms
	// must have the entry. One of an earlier term may still be around and not know.
	by uint64
}

// safety compares what all nodes report with the promises of Raft. It sees everything that
// happens, in one order, which no node of the cluster can.
type safety struct {
	quorum  int
	broken  map[string]error // the first violation of each invariant
	leaders invariant.Fixed[term, sim.NodeID]
	votes   invariant.Fixed[ballot, string]
	// digests and before describe every entry that a leader has sent or a node has stored: its
	// content, and the term of the entry before it.
	digests invariant.Fixed[position, string]
	before  invariant.Fixed[position, uint64]
	commits []commit  // by index; the first one is the beginning of the log
	disks   []storage // by node

	boots, elections, snapshots int
	// gaps counts entries that a check could not follow back to a known one. It must
	// stay zero, or the checks are weaker than they look.
	gaps int
}

func newSafety(nodes int) *safety {
	return &safety{quorum: nodes/2 + 1, broken: map[string]error{}, commits: []commit{{}}, disks: make([]storage, nodes)}
}

// fail records a violation. Only the first one of each kind counts.
func (s *safety) fail(name string, err error) {
	if err != nil && s.broken[name] == nil {
		s.broken[name] = err
	}
}

// observe takes the next report of a node.
func (s *safety) observe(node sim.NodeID, r witness.Report) error {
	if int(node) >= len(s.disks) {
		return fmt.Errorf("raftkv: a report of %v, which is no server", node)
	}
	d := &s.disks[node]
	switch r.Kind {
	case witness.Boot:
		s.boots++
		s.fail(durable, d.boot(r))
	case witness.SaveState, witness.SaveLog, witness.SaveSnapshot:
		if r.Kind == witness.SaveSnapshot {
			s.snapshots++
		}
		log := r.Log
		if r.Kind == witness.SaveLog {
			log = append(d.upTo(r.Log), r.Log...)
		}
		s.learn(log)
		s.fail(durable, d.begin(r))
	case witness.Saved:
		return d.end()
	case witness.Vote:
		s.fail(oneVote, s.votes.Observe(ballot{node, r.Term}, r.Candidate))
	case witness.Lead:
		if len(r.Log) == 0 {
			return errors.New("raftkv: a leader reports a message without a position")
		}
		if _, known := s.leaders.Get(term(r.Term)); !known {
			s.elections++
		}
		s.fail(oneLeader, s.leaders.Observe(term(r.Term), node))
		s.learn(r.Log)
		s.lead(r)
	default:
		return fmt.Errorf("raftkv: unknown report %q", r.Kind)
	}
	return nil
}

// learn takes in a piece of a log. The first entry can be a mere position.
func (s *safety) learn(log []witness.Entry) {
	for i, e := range log {
		if e.Digest != "" {
			s.fail(logMatching, s.digests.Observe(at(e), e.Digest))
		}
		if i > 0 {
			s.fail(logMatching, s.before.Observe(at(e), log[i-1].Term))
		}
	}
}

// back follows a log from an entry back to the one with the given index.
func (s *safety) back(from position, index uint64) (position, bool) {
	for from.index > index {
		before, ok := s.before.Get(from)
		if !ok {
			s.gaps++
			return position{}, false
		}
		from = position{from.index - 1, before}
	}
	return from, true
}

// lead checks what a leader sends: that it has what was committed before its term, and that what it
// calls committed is.
func (s *safety) lead(r witness.Report) {
	last := at(r.Log[len(r.Log)-1])

	// If the last entry that both must have is the same, so are all before it.
	known := min(last.index, uint64(len(s.commits)-1))
	for known > 0 && s.commits[known].by > r.Term {
		known--
	}
	if have, ok := s.back(last, known); ok && have.term != s.commits[known].term {
		s.fail(complete, fmt.Errorf("the leader of term %d has %v, but %v was committed in term %d",
			r.Term, have, position{known, s.commits[known].term}, s.commits[known].by))
	}

	// The message may have less than what is committed, and then another one tells the rest.
	top, ok := s.back(last, min(r.Commit, last.index))
	if !ok {
		return
	}
	var fresh []uint64 // the terms of the entries that are newly committed, the last one first
	for p := top; p.index >= uint64(len(s.commits)); {
		fresh = append(fresh, p.term)
		if p, ok = s.back(p, p.index-1); !ok {
			return
		}
	}
	if len(fresh) > 0 {
		s.fail(onQuorum, s.checkQuorum(top))
	}
	slices.Reverse(fresh)
	for _, t := range fresh {
		s.commits = append(s.commits, commit{term: t, by: r.Term})
	}
	if have := s.commits[top.index]; have.term != top.term {
		s.fail(committed, fmt.Errorf("the leader of term %d calls %v committed, but %v was committed in term %d",
			r.Term, top, position{top.index, have.term}, have.by))
		return
	}
	for i := top.index; i > 0 && s.commits[i].by > r.Term; i-- {
		s.commits[i].by = r.Term
	}
}

// checkQuorum says whether enough nodes would still have an entry if all lost power now.
func (s *safety) checkQuorum(p position) error {
	var have []sim.NodeID
	for i := range s.disks {
		if s.disks[i].has(p) {
			have = append(have, sim.NodeID(i))
		}
	}
	if len(have) >= s.quorum {
		return nil
	}
	return fmt.Errorf("%v is committed, but only %v have it on disk", p, have)
}

// committedLen is the index of the last entry that is known to be committed.
func (s *safety) committedLen() int { return len(s.commits) - 1 }

// contents are what a storage holds.
type contents struct {
	term     uint64
	vote     string
	log      []witness.Entry // begins with a position, as in raft.Storage; empty at first
	snapshot witness.Entry
}

func (c contents) equal(d contents) bool {
	return c.term == d.term && c.vote == d.vote && c.snapshot == d.snapshot && slices.Equal(c.log, d.log)
}

func (c contents) String() string {
	log := "no log"
	if n := len(c.log); n > 0 {
		log = fmt.Sprintf("a log from %v to %v", at(c.log[0]), at(c.log[n-1]))
	}
	return fmt.Sprintf("term %d, vote %q, %s, a snapshot up to %d", c.term, c.vote, log, c.snapshot.Index)
}

// apply returns the contents after a write.
func (c contents) apply(r witness.Report) (contents, error) {
	switch r.Kind {
	case witness.SaveState:
		c.term, c.vote = r.Term, r.Vote
	case witness.SaveSnapshot:
		c = contents{r.Term, r.Vote, r.Log, r.Snapshot}
	default:
		log := c.log
		if len(log) == 0 {
			log = []witness.Entry{{}}
		}
		first, next := log[0].Index, log[len(log)-1].Index+1
		add := r.Log
		if len(add) > 0 && add[0].Index <= first { // the snapshot has these
			add = add[min(first+1-add[0].Index, uint64(len(add))):]
		}
		if len(add) == 0 {
			return c, nil
		}
		if add[0].Index > next {
			return c, fmt.Errorf("the entries from %d on were stored after a log that ends at %d", add[0].Index, next-1)
		}
		c.log = append(slices.Clone(log[:add[0].Index-first]), add...)
	}
	return c, nil
}

// storage is what a storage must still have after any crash.
type storage struct {
	confirmed contents
	// during is what the storage has if the write in progress is carried out. Until it is
	// confirmed, a crash can leave either.
	during  contents
	writing bool
}

func (d *storage) begin(r witness.Report) error {
	if d.writing {
		return errors.New("two writes at the same time")
	}
	next, err := d.confirmed.apply(r)
	if err != nil {
		return err
	}
	d.during, d.writing = next, true
	return nil
}

func (d *storage) end() error {
	if !d.writing {
		return errors.New("raftkv: the end of a write that has not begun")
	}
	d.confirmed, d.during, d.writing = d.during, contents{}, false
	return nil
}

// boot compares what a storage returns after a restart with what it has promised. What it returned
// at the boot before is a promise, too: the node has acted on it.
func (d *storage) boot(r witness.Report) error {
	got := contents{r.Term, r.Vote, r.Log, r.Snapshot}.normal()
	want := []contents{d.confirmed}
	if d.writing {
		// A snapshot and the log are two files, and there is a moment between them.
		between := d.confirmed
		between.snapshot = d.during.snapshot
		want = append(want, between, d.during)
	}
	ok := slices.ContainsFunc(want, func(c contents) bool { return got.equal(c.normal()) })
	d.confirmed, d.during, d.writing = got, contents{}, false
	if !ok {
		return fmt.Errorf("after a restart the storage has %v, but before it had %v", got, want[0])
	}
	return nil
}

// normal gives a storage that was never written the form in which an empty one is read.
func (c contents) normal() contents {
	if len(c.log) == 0 {
		c.log = []witness.Entry{{}}
	}
	return c
}

// upTo returns the entry in front of those in add, if the storage has it.
func (d *storage) upTo(add []witness.Entry) []witness.Entry {
	log := d.confirmed.normal().log
	if len(add) == 0 || add[0].Index <= log[0].Index || add[0].Index-log[0].Index > uint64(len(log)) {
		return nil
	}
	return []witness.Entry{log[add[0].Index-log[0].Index-1]}
}

func (d *storage) has(p position) bool {
	log := d.confirmed.log
	if p.index == 0 {
		return true
	}
	if len(log) == 0 || p.index > log[len(log)-1].Index {
		return false
	}
	if p.index < log[0].Index {
		return true // in the snapshot, which only has what is committed
	}
	return log[p.index-log[0].Index].Term == p.term
}
