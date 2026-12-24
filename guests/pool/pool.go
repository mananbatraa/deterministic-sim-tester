package main

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"
)

// Conn is a connection. Nothing is behind it.
type Conn struct {
	ID int
}

// Dialer opens a connection, which takes time and can fail.
type Dialer func(ctx context.Context) (*Conn, error)

// grant is what a waiter gets: a connection, or the right to open one.
type grant struct {
	conn *Conn // nil for the right to open one
}

// Pool shares at most max connections between any number of goroutines. It opens
// them when they are needed. Those who find none free wait in line.
type Pool struct {
	dial Dialer
	max  int
	bug  string // a planted mistake; empty for the correct pool

	mu      sync.Mutex
	open    int // connections, and rights to open one that somebody holds
	idle    []*Conn
	waiters []chan grant // in the order in which they came
	starved int          // how many gave up although there was room
}

// NewPool returns an empty pool.
func NewPool(limit int, dial Dialer, bug string) *Pool {
	return &Pool{dial: dial, max: limit, bug: bug}
}

// Get returns a connection that belongs to the caller until Put or Discard. It gives up
// when ctx ends.
func (p *Pool) Get(ctx context.Context) (*Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.mu.Lock()
	if n := len(p.idle); n > 0 {
		c := p.idle[n-1]
		p.idle = p.idle[:n-1]
		p.mu.Unlock()
		return c, nil
	}
	if p.open < p.max {
		if p.bug != bugLateCount {
			p.open++ // before the lock is released, or others would open too many
		}
		p.mu.Unlock()
		return p.connect(ctx)
	}
	// The buffer lets the giver go on without waiting for this goroutine.
	turn := make(chan grant, 1)
	p.waiters = append(p.waiters, turn)
	p.mu.Unlock()

	select {
	case g := <-turn:
		return p.use(ctx, g)
	case <-ctx.Done():
	}

	p.mu.Lock()
	i := slices.Index(p.waiters, turn)
	if i >= 0 && (p.open < p.max || len(p.idle) > 0) {
		p.starved++ // whoever made the room should have passed it on
	}
	if i >= 0 && p.bug != bugGhostWaiter {
		p.waiters = slices.Delete(p.waiters, i, i+1)
	}
	p.mu.Unlock()
	if i < 0 && p.bug != bugLostGrant {
		// Both happened at once: somebody has already handed something over.
		p.release(<-turn)
	}
	return nil, ctx.Err()
}

func (p *Pool) use(ctx context.Context, g grant) (*Conn, error) {
	if g.conn != nil {
		return g.conn, nil
	}
	return p.connect(ctx)
}

// connect opens a connection for a caller who has the right to.
func (p *Pool) connect(ctx context.Context) (*Conn, error) {
	c, err := p.dial(ctx)
	if err == nil {
		if p.bug == bugLateCount {
			p.mu.Lock()
			p.open++
			p.mu.Unlock()
		}
		return c, nil
	}
	switch p.bug {
	case bugFailedDial:
		// The right to open a connection is lost.
	case bugLateCount:
		// It was never taken.
	default:
		p.release(grant{})
	}
	return nil, err
}

// Put returns a connection to the pool.
func (p *Pool) Put(c *Conn) { p.release(grant{conn: c}) }

// Discard gives up a connection that is broken. Another one may be opened instead.
func (p *Pool) Discard(*Conn) {
	if p.bug == bugQuietDiscard {
		p.mu.Lock()
		p.open-- // but nobody tells those who wait
		p.mu.Unlock()
		return
	}
	p.release(grant{})
}

// Starved returns how many callers gave up although the pool had room for them, which
// must never happen.
func (p *Pool) Starved() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.starved
}

// release hands g to the first waiter, or keeps it if there is none.
func (p *Pool) release(g grant) {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case len(p.waiters) > 0:
		p.waiters[0] <- g
		p.waiters = p.waiters[1:]
	case g.conn != nil:
		p.idle = append(p.idle, g.conn)
	default:
		p.open--
	}
}

// Planted mistakes.
const (
	bugLateCount    = "late-count"
	bugGhostWaiter  = "ghost-waiter"
	bugLostGrant    = "lost-grant"
	bugFailedDial   = "failed-dial"
	bugQuietDiscard = "quiet-discard"
)

var errRefused = errors.New("connection refused")

// server is the other end of the connections. It counts them.
type server struct {
	limit    int
	mu       sync.Mutex
	lastID   int
	live     map[int]bool
	overflow func(n int)
	delay    func() time.Duration
	refuse   func() bool
}

func (s *server) dial(ctx context.Context) (*Conn, error) {
	select {
	case <-time.After(s.delay()):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if s.refuse() {
		return nil, errRefused
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastID++
	s.live[s.lastID] = true
	if len(s.live) > s.limit {
		s.overflow(len(s.live))
	}
	return &Conn{ID: s.lastID}, nil
}

func (s *server) hangUp(c *Conn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.live, c.ID)
}
