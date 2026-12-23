// Package election elects a leader among nodes that crash, as Raft does: time is
// divided into terms, every node has one vote per term, and whoever gets the votes
// of a majority leads for the rest of the term. A leader that cannot be heard is
// replaced in a later term.
//
// What must never happen is that two nodes lead in the same term. It takes little:
// every [Bug] is one rule that is easy to forget.
package election

import (
	"encoding/binary"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// Bug is a planted mistake.
type Bug uint8

// Planted bugs.
const (
	// None: everything is correct.
	None Bug = iota
	// ForgetVote stores the term but not the vote. A node that restarts votes
	// again in the same term.
	ForgetVote
	// CountTwice counts messages and not voters, so that a vote that the network
	// delivers twice counts twice.
	CountTwice
	// StaleVote does not look at the term of a vote. One that was given to the
	// candidate in an earlier term counts in the present one.
	StaleVote
	// ForgetOwnVote lets a candidate count its own vote without noting that it
	// gave it, so that it can give it to a rival too.
	ForgetOwnVote
)

var bugs = [...]struct{ name, about string }{
	None:          {"none", "everything is correct"},
	ForgetVote:    {"forget-vote", "a node that restarts can vote again in the same term"},
	CountTwice:    {"count-twice", "a vote that arrives twice counts twice"},
	StaleVote:     {"stale-vote", "a late vote for an earlier term counts in this one"},
	ForgetOwnVote: {"forget-own-vote", "a candidate votes for itself and for a rival"},
}

// String returns the bug's name.
func (b Bug) String() string {
	if int(b) < len(bugs) {
		return bugs[b].name
	}
	return "unknown"
}

// About says in one line what the bug does.
func (b Bug) About() string {
	if int(b) < len(bugs) {
		return bugs[b].about
	}
	return ""
}

// Bugs returns all planted bugs.
func Bugs() []Bug { return []Bug{ForgetVote, CountTwice, StaleVote, ForgetOwnVote} }

// RequestVote asks for a vote.
type RequestVote struct {
	// Term is the term in which the sender is a candidate.
	Term uint64
}

// Vote answers a RequestVote.
type Vote struct {
	// Term is the term of the voter.
	Term uint64
	// Granted reports whether the candidate has its vote in that term.
	Granted bool
}

// Heartbeat tells the others that there is a leader.
type Heartbeat struct {
	// Term is the term that the sender leads.
	Term uint64
}

// Role is what a node does at the moment.
type Role uint8

// Roles.
const (
	// Follower: it follows a leader or waits for one.
	Follower Role = iota
	// Candidate: it wants to lead.
	Candidate
	// Leader: it leads.
	Leader
)

// String returns the name of the role.
func (r Role) String() string {
	names := [...]string{"follower", "candidate", "leader"}
	if int(r) < len(names) {
		return names[r]
	}
	return "unknown"
}

const (
	stateKey     = "state"
	electionTag  = "election"
	heartbeatTag = "heartbeat"
	againTag     = "ask again"

	heartbeatEvery = 50 * time.Millisecond
	askEvery       = 50 * time.Millisecond
	// A follower waits for a random time between these before it stands itself.
	minPatience = 200 * time.Millisecond
	maxPatience = 400 * time.Millisecond
)

// nobody is the vote of a node that has not voted and the leader that is not
// known.
const nobody sim.NodeID = -1

// Node takes part in elections.
type Node struct {
	bug    Bug
	role   Role
	term   uint64
	vote   sim.NodeID // in this term
	leader sim.NodeID // of this term, as far as known
	voters []sim.NodeID
	timer  sim.TimerID // for the election or the next heartbeat
	again  sim.TimerID // for asking again
}

// NewNode returns a node with a planted bug, or a correct one for None.
func NewNode(bug Bug) *Node { return &Node{bug: bug, vote: nobody, leader: nobody} }

// Role returns the role of the node.
func (n *Node) Role() Role { return n.role }

// Term returns the latest term that the node has heard of.
func (n *Node) Term() uint64 { return n.term }

// Leader returns the leader of the term, or a negative number if the node does
// not know one.
func (n *Node) Leader() sim.NodeID { return n.leader }

// Start recovers term and vote.
func (n *Node) Start(ctx sim.Context) {
	if b, ok := ctx.Stable().Get(stateKey); ok && len(b) == 16 {
		n.term = binary.BigEndian.Uint64(b)
		n.vote = sim.NodeID(int64(binary.BigEndian.Uint64(b[8:])))
	}
	n.wait(ctx)
}

// save makes term and vote durable. Nothing may be sent before that.
func (n *Node) save(ctx sim.Context) {
	vote := n.vote
	if n.bug == ForgetVote {
		vote = nobody
	}
	b := binary.BigEndian.AppendUint64(nil, n.term)
	ctx.Stable().Put(stateKey, binary.BigEndian.AppendUint64(b, uint64(int64(vote))))
}

// wait starts the time after which the node becomes a candidate.
func (n *Node) wait(ctx sim.Context) {
	ctx.CancelTimer(n.timer)
	patience := ctx.Rand().Duration(minPatience, maxPatience)
	if ctx.Buggify("election: node is impatient") {
		patience /= 10
	}
	n.timer = ctx.SetTimer(patience, electionTag)
}

func (n *Node) broadcast(ctx sim.Context, msg sim.Message) {
	for _, id := range ctx.Nodes() {
		if id != ctx.ID() {
			ctx.Send(id, msg)
		}
	}
}

// Timer sends heartbeats or stands for election.
func (n *Node) Timer(ctx sim.Context, _ sim.TimerID, tag string) {
	switch tag {
	case heartbeatTag:
		n.broadcast(ctx, Heartbeat{Term: n.term})
		n.timer = ctx.SetTimer(heartbeatEvery, heartbeatTag)
	case againTag:
		n.ask(ctx)
	default:
		n.stand(ctx)
	}
}

// stand makes the node a candidate in a new term.
func (n *Node) stand(ctx sim.Context) {
	n.role, n.term, n.vote, n.leader = Candidate, n.term+1, ctx.ID(), nobody
	if n.bug == ForgetOwnVote {
		n.vote = nobody
	}
	n.voters = []sim.NodeID{ctx.ID()}
	n.save(ctx)
	ctx.CancelTimer(n.again)
	n.ask(ctx)
	n.wait(ctx)
}

// ask asks everyone who has not voted for the candidate yet, until it is none any
// more.
func (n *Node) ask(ctx sim.Context) {
	if n.role != Candidate {
		return
	}
	for _, id := range ctx.Nodes() {
		if !slices.Contains(n.voters, id) {
			ctx.Send(id, RequestVote{Term: n.term})
		}
	}
	n.again = ctx.SetTimer(askEvery, againTag)
}

// Receive handles a message. A newer term always ends the present one.
func (n *Node) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	var term uint64
	switch m := msg.(type) {
	case RequestVote:
		term = m.Term
	case Vote:
		term = m.Term
	case Heartbeat:
		term = m.Term
	default:
		ctx.Failf("node received %T", msg)
		return
	}
	if term > n.term {
		wasLeader := n.role == Leader
		n.role, n.term, n.vote, n.leader = Follower, term, nobody, nobody
		n.save(ctx)
		if wasLeader {
			n.wait(ctx) // its timer was for heartbeats
		}
	}

	switch m := msg.(type) {
	case RequestVote:
		granted := m.Term == n.term && (n.vote == nobody || n.vote == from)
		if granted {
			if n.vote != from {
				n.vote = from
				n.save(ctx)
			}
			if n.role != Leader {
				n.wait(ctx)
			}
		}
		ctx.Send(from, Vote{Term: n.term, Granted: granted})
	case Vote:
		if m.Granted && (m.Term == n.term || n.bug == StaleVote) {
			n.count(ctx, from)
		}
	case Heartbeat:
		if m.Term == n.term {
			n.role, n.leader = Follower, from
			n.wait(ctx)
		}
	}
}

func (n *Node) count(ctx sim.Context, voter sim.NodeID) {
	if n.role != Candidate || slices.Contains(n.voters, voter) && n.bug != CountTwice {
		return
	}
	n.voters = append(n.voters, voter)
	if len(n.voters) <= len(ctx.Nodes())/2 {
		return
	}
	n.role, n.leader = Leader, ctx.ID()
	ctx.CancelTimer(n.timer)
	n.broadcast(ctx, Heartbeat{Term: n.term})
	n.timer = ctx.SetTimer(heartbeatEvery, heartbeatTag)
}
