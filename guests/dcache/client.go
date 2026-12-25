//go:build wasip1

package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/guest"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/targets/dcache/report"
	"github.com/mananbatraa/distributed-cache/pkg/client"
)

// memory is how long a client with a cache of its own keeps a value.
const memory = 200 * time.Millisecond

// user is a client of the cache.
type user struct {
	bug string
	// c is the SDK as it comes. single does not repeat what may have been carried out: a repeated request would
	// set the time to live anew, and nobody could tell when a value has to be gone.
	c, single *client.Client
	near      map[string]remembered
}

type remembered struct {
	reply history.Reply
	at    time.Time
}

func connect(bug string) (*user, error) {
	options := client.Options{
		ReadFromReplicas: bug == report.ReadReplicas, RefreshInterval: time.Second,
		DialTimeout: 500 * time.Millisecond, ReadTimeout: 500 * time.Millisecond, WriteTimeout: 500 * time.Millisecond,
	}
	for i := range report.Layout {
		options.Seeds = append(options.Seeds, report.Address(i))
	}
	once := options
	once.MaxRetries = -1
	u := &user{bug: bug, near: map[string]remembered{}}
	var err error
	for range 100 { // the cluster may not have a primary yet
		if u.c, err = client.New(context.Background(), options); err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		if u.single, err = client.New(context.Background(), once); err == nil {
			return u, nil
		}
		_ = u.c.Close()
	}
	return nil, err
}

func (u *user) do(ctx context.Context, call history.Call) (reply history.Reply, err error) {
	switch call.Do {
	case history.Write:
		c, ttl := u.c, time.Duration(0)
		if report.KindOf(call.Key) == report.Brief {
			c, ttl = u.single, report.TTL
		}
		err = c.Set(ctx, call.Key, []byte(call.Value), ttl)
	case history.Delete:
		var n int64
		n, err = u.c.Del(ctx, call.Key)
		reply.OK = n > 0
	case history.Read:
		if known, ok := u.near[call.Key]; ok && u.bug == report.NearCache && time.Since(known.at) < memory {
			return known.reply, nil
		}
		var value []byte
		value, err = u.c.Get(ctx, call.Key)
		if errors.Is(err, client.ErrNotFound) {
			err = nil
		} else if err == nil {
			reply = history.Reply{Value: string(value), OK: true}
		}
		if err == nil {
			u.near[call.Key] = remembered{reply, time.Now()}
		}
	default:
		log.Panicf("no such action: %v", call)
	}
	return reply, err
}

// choose returns a random operation. Every value is written only once.
func choose(name string, n int, reads float64, settled bool) history.Call {
	kind, read, which := rand.IntN(10), rand.Float64() < reads, rand.IntN(4)
	value := fmt.Sprintf("%s.%d", name, n)
	switch {
	case kind == 0 && !settled:
		return history.Call{Do: history.Write, Key: report.Once + "." + value, Value: value}
	case kind < 4:
		call := history.Call{Do: history.Write, Key: fmt.Sprintf("%s.%d", report.Brief, which/2), Value: value}
		if read {
			call.Do, call.Value = history.Read, ""
		}
		return call
	default:
		call := history.Call{Do: history.Read, Key: fmt.Sprintf("%s.%d", report.Hot, which)}
		if !read {
			call.Do, call.Value = history.Write, value
			if rand.IntN(5) == 0 {
				call.Do, call.Value = history.Delete, ""
			}
		}
		return call
	}
}

// work does one random operation after the other and records what happens: until trouble, and then
// from settled to until.
func work(bug string, trouble, settled, until time.Duration) error {
	start := time.Now()
	name := guest.Hostname()
	if err := sidecars(name); err != nil {
		return err
	}
	u, err := connect(bug)
	if err != nil {
		return err
	}
	reads := 0.2 + 0.6*rand.Float64()
	for n := 1; ; n++ {
		guest.Pause(rand.N(100 * time.Millisecond))
		if at := time.Since(start); at > trouble && at < settled {
			time.Sleep(settled - at)
		}
		at := time.Since(start)
		if at > until {
			return nil
		}
		call := choose(name, n, reads, at >= settled)
		recorded := call
		if at < settled {
			recorded.Key = report.Unsettled(call.Key)
		}
		op, turn := guest.Begin(recorded)
		switch turn {
		case guest.Stop:
			return nil
		case guest.Skip:
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		reply, err := u.do(ctx, call)
		cancel()
		if err != nil {
			op.Info(err.Error())
			continue
		}
		op.OK(reply)
	}
}
