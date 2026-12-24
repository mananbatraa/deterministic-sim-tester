// Package lease guards a file with a lock that expires.
//
// A lock service hands out leases, so that a client that dies does not hold the
// lock forever. The price is that a client can believe that it holds the lock when
// it does not: its clock may be slow, it may have been frozen, or its write may
// have been under way for a long time. No amount of care in the client helps. What
// helps is a fencing token: every lease has a higher number than the one before,
// and the storage refuses whoever comes with a lower number than it has seen.
//
// Clients read the file, think, and write a new version based on what they read. If two of
// them ever hold the lock at once in a way that matters, an update is lost, and a
// linearizability check of the reads and the swaps shows it. Every [Bug] leaves out a part of
// the fence.
package lease

import (
	"encoding/binary"
	"strconv"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

// Bug is a planted mistake.
type Bug uint8

// Planted bugs.
const (
	// None: everything is correct.
	None Bug = iota
	// NoFencing lets the storage accept every write, as if a lease were a lock.
	NoFencing
	// FenceWrites checks tokens, but remembers only those of writes. A client
	// with a new lease reads the file, and then a write with an old lease still
	// gets through and makes what it read stale.
	FenceWrites
	// ForgetFence keeps the highest token in the memory of the storage, where a
	// crash erases it.
	ForgetFence
	// ForgetToken keeps the latest token in the memory of the lock service. After
	// a crash it hands out the same numbers again.
	ForgetToken
)

var bugs = [...]struct{ name, about string }{
	None:        {"none", "everything is correct"},
	NoFencing:   {"no-fencing", "the storage takes writes from clients whose lease is over"},
	FenceWrites: {"fence-writes", "the storage learns new tokens from writes only, not from reads"},
	ForgetFence: {"forget-fence", "the storage forgets the highest token in a crash"},
	ForgetToken: {"forget-token", "the lock service hands out tokens again after a crash"},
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
func Bugs() []Bug { return []Bug{NoFencing, FenceWrites, ForgetFence, ForgetToken} }

// Term is how long a lease lasts.
const Term = 300 * time.Millisecond

// Acquire asks for the lock.
type Acquire struct {
	// Seq numbers the requests of a client. A client that asks again takes a new
	// number, because its lease is counted from the moment it asked.
	Seq uint64
}

// Grant gives the lock for a [Term].
type Grant struct {
	// Seq is the number of the request.
	Seq uint64
	// Token is higher than that of every earlier lease.
	Token uint64
}

// Release gives the lock back.
type Release struct {
	// Token is that of the lease.
	Token uint64
}

const (
	tokenKey  = "token"
	expireTag = "expire"
)

func putUint(ctx sim.Context, key string, v uint64) {
	ctx.Stable().Put(key, binary.BigEndian.AppendUint64(nil, v))
}

func getUint(ctx sim.Context, key string) uint64 {
	b, ok := ctx.Stable().Get(key)
	if !ok || len(b) != 8 {
		return 0
	}
	return binary.BigEndian.Uint64(b)
}

// Locker is the lock service.
type Locker struct {
	bug    Bug
	token  uint64 // of the latest lease
	held   bool
	owner  sim.NodeID
	seq    uint64 // the owner's request
	expiry sim.TimerID
}

// NewLocker returns a lock service with a planted bug, or a correct one for None.
func NewLocker(bug Bug) *Locker { return &Locker{bug: bug} }

// Start recovers the latest token. A lease from before a crash may still be in
// force, so the lock is taken for one term.
func (l *Locker) Start(ctx sim.Context) {
	l.token = getUint(ctx, tokenKey)
	if ctx.Incarnation() > 1 {
		l.held, l.owner = true, -1
		l.expiry = ctx.SetTimer(Term, expireTag)
	}
}

// Timer ends a lease.
func (l *Locker) Timer(sim.Context, sim.TimerID, string) { l.held = false }

// Receive grants the lock if it is free. Otherwise it does not answer, and the
// client asks again.
func (l *Locker) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	switch m := msg.(type) {
	case Acquire:
		// An owner that asks again does not know that it has the lock, or does not
		// want it any more.
		if l.held && (l.owner != from || m.Seq <= l.seq) {
			return
		}
		ctx.CancelTimer(l.expiry)
		l.token++
		if l.bug != ForgetToken {
			putUint(ctx, tokenKey, l.token)
		}
		l.held, l.owner, l.seq = true, from, m.Seq
		l.expiry = ctx.SetTimer(Term, expireTag)
		ctx.Send(from, Grant{Seq: m.Seq, Token: l.token})
	case Release:
		// It may be a late one that is about an earlier lease.
		if l.held && m.Token == l.token {
			l.held = false
			ctx.CancelTimer(l.expiry)
		}
	default:
		ctx.Failf("lock service received %T", msg)
	}
}

// ReadFile asks the storage for the file.
type ReadFile struct {
	// Token is that of the reader's lease.
	Token uint64
}

// File is the answer to ReadFile.
type File struct {
	// Token is that of the request.
	Token uint64
	// Data is the content.
	Data string
}

// WriteFile replaces the file. A lease is good for one write.
type WriteFile struct {
	// Token is that of the writer's lease.
	Token uint64
	// Data is the new content.
	Data string
}

// Written confirms a WriteFile.
type Written struct {
	// Token is that of the request.
	Token uint64
}

// Refused answers a request whose lease is over.
type Refused struct {
	// Token is that of the request.
	Token uint64
}

// Initial is the content of the file at the beginning.
const Initial = "0"

const (
	fileKey  = "file"
	fenceKey = "fence"
	doneKey  = "done"
)

// Storage keeps the file.
type Storage struct {
	bug   Bug
	fence uint64 // the highest token seen
}

// NewStorage returns a storage with a planted bug, or a correct one for None.
func NewStorage(bug Bug) *Storage { return &Storage{bug: bug} }

// Start recovers the fence.
func (st *Storage) Start(ctx sim.Context) { st.fence = getUint(ctx, fenceKey) }

// Timer is unused.
func (st *Storage) Timer(sim.Context, sim.TimerID, string) {}

func (st *Storage) raise(ctx sim.Context, token uint64) {
	if token <= st.fence {
		return
	}
	st.fence = token
	if st.bug != ForgetFence {
		putUint(ctx, fenceKey, token)
	}
}

// Receive serves the holder of the latest lease that it has heard of.
func (st *Storage) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	switch m := msg.(type) {
	case ReadFile:
		if st.refuses(ctx, from, m.Token) {
			return
		}
		if st.bug != FenceWrites {
			st.raise(ctx, m.Token) // from now on, whoever had the lock before is out
		}
		data := Initial
		if b, ok := ctx.Stable().Get(fileKey); ok {
			data = string(b)
		}
		ctx.Send(from, File{Token: m.Token, Data: data})
	case WriteFile:
		// The latest write is only confirmed if it arrives again. Copies of earlier
		// ones are the business of the fence.
		if m.Token != getUint(ctx, doneKey) {
			if st.refuses(ctx, from, m.Token) {
				return
			}
			st.raise(ctx, m.Token)
			putUint(ctx, doneKey, m.Token)
			ctx.Stable().Put(fileKey, []byte(m.Data))
		}
		ctx.Send(from, Written{Token: m.Token})
	default:
		ctx.Failf("storage received %T", msg)
	}
}

func (st *Storage) refuses(ctx sim.Context, from sim.NodeID, token uint64) bool {
	if token >= st.fence || st.bug == NoFencing {
		return false
	}
	ctx.Send(from, Refused{Token: token})
	return true
}

// Workload says what a client does.
type Workload struct {
	// Pause is the longest pause after an update, Work the longest time between
	// the read and the write.
	Pause, Work time.Duration
	// Retry is when to send a request again.
	Retry time.Duration
	// Until is when to stop, on the client's clock.
	Until time.Duration
	// Gate, if set, decides which operations are carried out.
	Gate *target.Gate
}

const (
	pauseTag = "pause"
	workTag  = "work"
	retryTag = "retry"
	leaseTag = "lease"
	lateTag  = "late write"
)

type state uint8

const (
	resting state = iota
	acquiring
	reading
	working
	writing
)

// Client updates the file again and again, each time under a new lease. It counts
// its lease from before it asked for it, and a timer stops it when the lease is
// over. After it was frozen it may still send a write that was due before that. A
// look at the clock would not prevent it, because the client can be frozen right
// after it looked.
//
// It records each read, and each write as a swap from what it read to what it
// wrote. After a crash it starts afresh; an operation that was under way stays
// without an answer.
type Client struct {
	locker, storage sim.NodeID
	load            Workload
	rec             *history.Recorder
	watch           Watch

	state state
	seq   uint64
	asked time.Duration
	token uint64
	old   string
	fresh string
	op    int

	retry, lease, work sim.TimerID

	late *WriteFile // a write that was held up on its way out
}

// Watch is told what happens to a client. Any of the functions may be nil.
type Watch struct {
	// Granted is called for every lease that the client gets.
	Granted func(client sim.NodeID, g Grant)
	// Updated is called for every update that is confirmed.
	Updated func()
	// Refused is called when the storage turns a request down, even if the client
	// has already given up on it.
	Refused func()
}

// NewClient returns a client that records its operations in rec.
func NewClient(locker, storage sim.NodeID, load Workload, rec *history.Recorder, watch Watch) *Client {
	return &Client{locker: locker, storage: storage, load: load, rec: rec, watch: watch}
}

// Start begins with a pause.
func (c *Client) Start(ctx sim.Context) {
	c.seq = uint64(ctx.Incarnation()) << 32 // higher than anything it used before
	c.rest(ctx)
}

// rest drops everything and pauses.
func (c *Client) rest(ctx sim.Context) {
	ctx.CancelTimer(c.retry)
	ctx.CancelTimer(c.lease)
	ctx.CancelTimer(c.work)
	c.state = resting
	if ctx.Now() < c.load.Until {
		ctx.SetTimer(c.load.Gate.Wait()+ctx.Rand().Duration(0, c.load.Pause), pauseTag)
	}
}

// Timer continues after a pause, repeats a request or ends the lease.
func (c *Client) Timer(ctx sim.Context, _ sim.TimerID, tag string) {
	switch tag {
	case pauseTag:
		switch c.load.Gate.Next() {
		case target.Skip:
			c.rest(ctx)
		case target.Go:
			c.state = acquiring
			c.send(ctx)
		}
	case retryTag:
		c.send(ctx)
	case workTag:
		c.state = writing
		c.fresh = strconv.Itoa(int(ctx.ID())) + "." + strconv.FormatUint(c.seq, 10)
		c.op = c.rec.Invoke(int(ctx.ID()), history.Call{Do: history.CAS, Key: fileKey, Old: c.old, Value: c.fresh})
		// A callback takes no time, so the simulator cannot freeze a client in the
		// middle of one. This does it: the client goes on, and the write leaves later.
		if c.late == nil && ctx.Buggify("lease: client is held up before it writes") {
			c.late = &WriteFile{Token: c.token, Data: c.fresh}
			ctx.SetTimer(ctx.Rand().Duration(0, 10*Term), lateTag)
			return
		}
		c.send(ctx)
	case lateTag:
		ctx.Send(c.storage, *c.late)
		c.late = nil
	case leaseTag:
		if c.state != working {
			c.check(ctx, c.rec.Info(c.op, "the lease ran out"))
		}
		c.rest(ctx)
	}
}

// send sends the request of the present state.
func (c *Client) send(ctx sim.Context) {
	switch c.state {
	case acquiring:
		c.seq++
		c.asked = ctx.Now()
		ctx.Send(c.locker, Acquire{Seq: c.seq})
	case reading:
		ctx.Send(c.storage, ReadFile{Token: c.token})
	case writing:
		ctx.Send(c.storage, WriteFile{Token: c.token, Data: c.fresh})
	default:
		ctx.Failf("the client has nothing to send in state %d", c.state)
		return
	}
	c.retry = ctx.SetTimer(c.load.Retry, retryTag)
}

// Receive takes the answer to the present request and ignores all others.
func (c *Client) Receive(ctx sim.Context, _ sim.NodeID, msg sim.Message) {
	switch m := msg.(type) {
	case Grant:
		if c.state != acquiring || m.Seq != c.seq {
			return // the lease runs out unused
		}
		ctx.CancelTimer(c.retry)
		c.token = m.Token
		if c.watch.Granted != nil {
			c.watch.Granted(ctx.ID(), m)
		}
		left := c.asked + Term - ctx.Now()
		if left <= 0 {
			c.rest(ctx)
			return
		}
		c.lease = ctx.SetTimer(left, leaseTag)
		c.state = reading
		c.op = c.rec.Invoke(int(ctx.ID()), history.Call{Do: history.Read, Key: fileKey})
		c.send(ctx)
	case File:
		if c.state != reading || m.Token != c.token {
			return
		}
		ctx.CancelTimer(c.retry)
		c.old = m.Data
		c.check(ctx, c.rec.OK(c.op, history.Reply{Value: m.Data, OK: true}))
		c.state = working
		c.work = ctx.SetTimer(ctx.Rand().Duration(0, c.load.Work), workTag)
	case Written:
		if c.state != writing || m.Token != c.token {
			return
		}
		if c.watch.Updated != nil {
			c.watch.Updated()
		}
		c.check(ctx, c.rec.OK(c.op, history.Reply{OK: true}))
		ctx.Send(c.locker, Release{Token: c.token})
		c.rest(ctx)
	case Refused:
		if c.watch.Refused != nil {
			c.watch.Refused()
		}
		if m.Token != c.token || c.state != reading && c.state != writing {
			return
		}
		if c.state == reading {
			c.check(ctx, c.rec.Fail(c.op, "refused"))
		} else {
			// Not a failure: this may be about a second copy of the write, and the
			// first got through.
			c.check(ctx, c.rec.Info(c.op, "refused"))
		}
		c.rest(ctx)
	default:
		ctx.Failf("client received %T", msg)
	}
}

func (c *Client) check(ctx sim.Context, err error) {
	if err != nil {
		ctx.Failf("the client keeps bad records: %v", err)
	}
}
