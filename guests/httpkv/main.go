//go:build wasip1

// Command httpkv runs the server or a client of package kv inside of a simulation:
//
//	httpkv server BUG
//	httpkv client SERVER UNTIL
package main

import (
	"context"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/guest"
	"github.com/mananbatraa/deterministic-sim-tester/guests/httpkv/kv"
	"github.com/mananbatraa/deterministic-sim-tester/history"
)

func main() {
	log.SetFlags(0)
	switch os.Args[1] {
	case "server":
		store, err := kv.Open("/data", kv.Options{Bug: os.Args[2], Rare: guest.Buggify})
		if err != nil {
			log.Panic(err)
		}
		l, err := guest.Listen("tcp", ":80")
		if err != nil {
			log.Panic(err)
		}
		log.Panic(http.Serve(l, kv.Handler(store)))
	case "client":
		until, err := time.ParseDuration(os.Args[3])
		if err != nil {
			log.Panic(err)
		}
		client(os.Args[2], until)
	}
}

// client does one random operation after the other and records what happens.
func client(server string, until time.Duration) {
	start := time.Now()
	c := &kv.Client{
		HTTP: &http.Client{
			Transport: &http.Transport{DialContext: guest.DialContext, IdleConnTimeout: time.Second},
			Timeout:   250 * time.Millisecond,
		},
		Server: "http://" + server, Name: guest.Hostname(), Retry: 100 * time.Millisecond,
	}
	// Runs differ in what they are heavy on: some clients mostly read, some write.
	reads := rand.Float64()
	seen := map[string]string{"x": "none", "y": "none"} // the latest value of each key, as far as known
	for n := 1; time.Since(start) < until; n++ {
		guest.Pause(rand.N(30 * time.Millisecond))
		call := history.Call{Key: []string{"x", "y"}[rand.IntN(2)]}
		// Every value is written only once, so that a value tells where it is from. Some
		// are too long for one packet.
		fresh := pad(c.Name+"."+strconv.Itoa(n), rand.IntN(2)*rand.IntN(4000))
		switch {
		case rand.Float64() < reads:
			call.Do = history.Read
		case rand.IntN(2) == 0:
			call.Do, call.Value = history.Write, short(fresh)
		default:
			call.Do, call.Old, call.Value = history.CAS, short(seen[call.Key]), short(fresh)
		}
		op, turn := guest.Begin(call)
		switch turn {
		case guest.Stop:
			return
		case guest.Skip:
			continue
		}
		var reply history.Reply
		var err error
		// Some give up early, so that what they have begun is not done again.
		patience := 50*time.Millisecond + rand.N(550*time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		switch call.Do {
		case history.Write:
			err = c.Put(ctx, call.Key, fresh)
		case history.CAS:
			reply.OK, err = c.CAS(ctx, call.Key, seen[call.Key], fresh)
		case history.Read:
			var value string
			if value, reply.OK, err = c.Get(ctx, call.Key); reply.OK {
				reply.Value, seen[call.Key] = short(value), value
			}
		}
		cancel()
		if err != nil {
			op.Info("no answer")
			continue
		}
		op.OK(reply)
		if call.Do == history.Write || call.Do == history.CAS && reply.OK {
			seen[call.Key] = fresh
		}
	}
}

// pad makes a value longer. short undoes it, but only if all of the value is there.
func pad(value string, n int) string { return value + strings.Repeat(" ", n) + "." }

func short(value string) string {
	text, whole := strings.CutSuffix(value, ".")
	text = strings.TrimRight(text, " ")
	if !whole && value != "none" {
		text += " (cut off)"
	}
	return text
}
