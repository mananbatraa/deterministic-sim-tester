//go:build wasip1

// Command raftkv runs a node or a client of raft-kv-store inside of a simulation. The code of that
// project is used as it is: its Raft, its write-ahead log, its HTTP transport, its server and its client.
//
//	raftkv node BUG NODE...
//	raftkv client BUG UNTIL NODE...
package main

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"slices"
	"strconv"
	"time"

	"github.com/mananbatraa/raft-kv-store/client"
	"github.com/mananbatraa/raft-kv-store/kv"
	"github.com/mananbatraa/raft-kv-store/raft"
	"github.com/mananbatraa/raft-kv-store/server"
	"github.com/mananbatraa/raft-kv-store/transport/httpraft"

	"github.com/mananbatraa/deterministic-sim-tester/guest"
	"github.com/mananbatraa/deterministic-sim-tester/guests/raftkv/mend"
	"github.com/mananbatraa/deterministic-sim-tester/guests/raftkv/mistake"
	"github.com/mananbatraa/deterministic-sim-tester/guests/raftkv/relay"
	"github.com/mananbatraa/deterministic-sim-tester/guests/raftkv/witness"
	"github.com/mananbatraa/deterministic-sim-tester/history"
)

const dataDir = "/data"

func main() {
	log.SetFlags(0)
	bug := os.Args[2]
	switch os.Args[1] {
	case "node":
		log.Panic(node(bug, os.Args[3:]))
	case "client":
		until, err := time.ParseDuration(os.Args[3])
		if err != nil {
			log.Panic(err)
		}
		work(bug, until, os.Args[4:])
	}
}

// report tells the harness what the node does.
func report(r witness.Report) {
	b, err := json.Marshal(r)
	if err != nil {
		log.Panic(err)
	}
	if _, err := guest.Call("raft.report", b); err != nil {
		log.Panic(err)
	}
}

// node does what cmd/kvnode does, without its flags and metrics.
func node(bug string, names []string) error {
	id := guest.Hostname()
	files, err := mend.Open(dataDir, bug)
	if err != nil {
		return err
	}
	peers, addresses := map[string]string{}, map[string]string{}
	for _, name := range names {
		addresses[name] = "http://" + name + ":80"
		if name == id {
			continue
		}
		if peers[name], err = sidecar(name); err != nil {
			return err
		}
	}
	cfg := kv.Config{
		Raft: raft.Config{
			ID: id, Peers: names,
			Transport: witness.NewTransport(httpraft.NewTransport(peers), report),
			Storage:   mistake.Storage(bug, witness.NewStorage(slow{files}, report)),
			// Small, so that snapshots are taken often and need several messages.
			SnapshotChunkSize: 500, MaxEntriesPerAppend: 8,
			Seed: rand.Int64(),
		},
		MaxRaftState: 4000,
	}
	leader := "" // whoever is ready
	if mistake.Config(bug, id == names[0], &cfg) {
		leader = names[0]
	}
	replica, err := kv.NewServer(cfg)
	if err != nil {
		return err
	}
	go transfers(replica.Node(), leader)
	api := server.New(replica, witness.NewHandler(mistake.Handler(bug, replica.Node()), report), server.Options{
		Peers: addresses, Membership: replica.Node(), RequestTimeout: time.Second,
	})
	l, err := guest.Listen("tcp", ":80")
	if err != nil {
		return err
	}
	return http.Serve(l, api)
}

// sidecar returns the address of a relay to another node. The HTTP transport of raft-kv-store dials with
// package net, which has only a loopback here.
func sidecar(name string) (string, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", err
	}
	go func() {
		log.Panic(relay.Serve(l, time.Second, func(ctx context.Context) (net.Conn, error) {
			return guest.DialContext(ctx, "tcp", name+":80")
		}))
	}()
	return "http://" + l.Addr().String(), nil
}

// slow makes some writes of the log wait. A sync of the simulated disk stops the whole program, but
// that of a real one lets the other goroutines go on, and this does, too.
type slow struct{ raft.Storage }

func (s slow) Append(entries []raft.Entry) error {
	if guest.Buggify("slow append") {
		time.Sleep(rand.N(100 * time.Millisecond))
	}
	return s.Storage.Append(entries)
}

// transfers has a leader hand over now and then, as an operator would before an update. If there is a
// preferred leader, it gets the lead as soon as it can.
func transfers(n *raft.Node, preferred string) {
	for {
		time.Sleep(100 * time.Millisecond)
		_, leads := n.State()
		if leads && (preferred != "" && preferred != n.ID() || guest.Buggify("transfer leadership")) {
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			_ = n.TransferLeadership(ctx, preferred) // it may fail, and the next one may not
			cancel()
		}
	}
}

// consistencies are the ways to read that are promised to be linearizable.
var consistencies = []client.Consistency{
	client.Linearizable, client.Lease, client.LogRead, client.Follower, client.FollowerLease,
}

// work does one random operation after the other and records what happens.
func work(bug string, until time.Duration, names []string) {
	start := time.Now()
	name := guest.Hostname()
	endpoints := make([]string, len(names))
	for i, n := range names {
		endpoints[i] = "http://" + n + ":80"
	}
	rand.Shuffle(len(endpoints), func(i, j int) { endpoints[i], endpoints[j] = endpoints[j], endpoints[i] })
	c, err := client.New(endpoints, client.WithClientID(name), client.WithHTTPClient(&http.Client{
		Transport: &http.Transport{DialContext: guest.DialContext, IdleConnTimeout: time.Second},
		Timeout:   200 * time.Millisecond,
	}))
	if err != nil {
		log.Panic(err)
	}
	// Runs differ in what they are heavy on.
	reads := rand.Float64()
	ways := slices.Clone(consistencies)
	rand.Shuffle(len(ways), func(i, j int) { ways[i], ways[j] = ways[j], ways[i] })
	ways = ways[:1+rand.IntN(len(ways))]
	seen := map[string]string{"x": "none", "y": "none"} // the latest value of each key, as far as known
	for n := 1; time.Since(start) < until; n++ {
		guest.Pause(rand.N(60 * time.Millisecond))
		call := history.Call{Key: []string{"x", "y"}[rand.IntN(2)]}
		fresh := name + "." + strconv.Itoa(n) // every value is written only once
		way := mistake.Consistency(bug, ways[rand.IntN(len(ways))])
		switch {
		case rand.Float64() < reads:
			call.Do = history.Read
		case rand.IntN(8) == 0:
			call.Do = history.Delete
		case rand.IntN(2) == 0:
			call.Do, call.Value = history.Write, fresh
		default:
			call.Do, call.Old, call.Value = history.CAS, seen[call.Key], fresh
		}
		// Some give up early, so that nobody repeats what they have begun.
		patience := 50*time.Millisecond + rand.N(950*time.Millisecond)
		op, turn := guest.Begin(call)
		switch turn {
		case guest.Stop:
			return
		case guest.Skip:
			continue
		}
		var reply history.Reply
		ctx, cancel := context.WithTimeout(context.Background(), patience)
		switch call.Do {
		case history.Write:
			err = c.Put(ctx, call.Key, call.Value)
		case history.Delete:
			reply.OK, err = c.Delete(ctx, call.Key)
		case history.CAS:
			reply.OK, _, err = c.CAS(ctx, call.Key, &call.Old, call.Value)
		case history.Read:
			reply.Value, reply.OK, err = c.Get(ctx, call.Key, way)
		}
		cancel()
		if err != nil {
			var refused *client.APIError
			if errors.As(err, &refused) {
				guest.Failf("%v: %v", call, err) // no request of this client is wrong
			}
			op.Info("no answer")
			continue
		}
		op.OK(reply)
		switch {
		case call.Do == history.Read && reply.OK:
			seen[call.Key] = reply.Value
		case call.Do == history.Write || call.Do == history.CAS && reply.OK:
			seen[call.Key] = call.Value
		}
	}
}
