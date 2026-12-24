package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

func counter() Dialer {
	id := 0
	return func(context.Context) (*Conn, error) {
		id++
		return &Conn{ID: id}, nil
	}
}

func get(t *testing.T, p *Pool) *Conn {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c, err := p.Get(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestPoolReusesConnections(t *testing.T) {
	p := NewPool(2, counter(), "")
	a, b := get(t, p), get(t, p)
	if a.ID != 1 || b.ID != 2 {
		t.Fatal(a, b)
	}
	p.Put(a)
	if c := get(t, p); c != a {
		t.Errorf("got %v, want the idle connection", c)
	}
	p.Discard(b)
	if c := get(t, p); c.ID != 3 {
		t.Errorf("got %v, want a new connection", c)
	}
}

func TestPoolGivesUp(t *testing.T) {
	p := NewPool(1, counter(), "")
	c := get(t, p)
	ctx, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	if _, err := p.Get(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if _, err := p.Get(ctx); !errors.Is(err, context.DeadlineExceeded) || len(p.waiters) != 0 {
		t.Fatal(err, p.waiters)
	}
	p.Put(c)
	if got := get(t, p); got != c {
		t.Error("the connection went to the waiter that had given up")
	}
}

func TestPoolRecoversFromFailedDials(t *testing.T) {
	fail := true
	p := NewPool(1, func(context.Context) (*Conn, error) {
		if fail {
			return nil, errRefused
		}
		return &Conn{ID: 1}, nil
	}, "")
	if _, err := p.Get(context.Background()); !errors.Is(err, errRefused) {
		t.Fatal(err)
	}
	fail = false
	get(t, p)
}

// The program also works in real time, where the race detector can look at it.
func TestRunInRealTime(t *testing.T) {
	if res := run("", 300*time.Millisecond); res.problem != "" || res.used == 0 {
		t.Errorf("%+v", res)
	}
}
