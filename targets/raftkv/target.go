// Package raftkv tests a real distributed system on the wasm engine:
// https://github.com/mananbatraa/raft-kv-store, a key-value store that is replicated with Raft. Three
// nodes and three clients are programs of their own (guests/raftkv), and nothing in the code of the project was
// changed for it. They talk HTTP over simulated TCP, and the nodes keep their logs on simulated disks.
//
// The history of the clients must be linearizable, for all five ways to read that promise it. That is the
// view from outside. From inside, every vote, every message of a leader and every write to a disk is
// compared with the invariants of Raft, which finds a violation when it happens and not when a client
// gets to see it.
package raftkv

import (
	"bytes"
	"encoding/json"
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/guests"
	"github.com/mananbatraa/deterministic-sim-tester/guests/raftkv/witness"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/lincheck"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sim/tcp"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/wasm"
	"github.com/mananbatraa/deterministic-sim-tester/wasm/bridge"
)

const (
	healed = 3 * time.Second
	// end is when the clients stop, on their clocks. After healing, a disk can need another second for a sync
	// that it has begun, then the nodes elect a leader, and a client that has waited longer and longer
	// between its attempts needs up to a second more.
	end = 6 * time.Second
)

// bugs are the planted mistakes. The programs know them by the same names.
var bugs = []target.Bug{
	{Name: "forget-vote", About: "votes without storing it"},
	{Name: "ack-early", About: "confirms entries before they are on the disk"},
	{Name: "any-log", About: "votes for candidates whose logs are behind"},
	{Name: "uneven-timeouts", About: "the preferred leader has a longer election timeout than the others, which breaks leases"},
	{Name: "stale-reads", About: "clients read from any node without asking the leader"},
	{Name: "one-session", About: "remembers the latest request of only one client"},
	{Name: "found-dir-sync", About: "raft-kv-store as published: a new log can vanish with its directory entry"},
	{Name: "found-log-sync", About: "raft-kv-store as published: takes what it finds in the log for durable"},
	{Name: "found-zero-tail", About: "raft-kv-store as published: refuses to start after a power failure during a write"},
}

// kinds are the faults that raft-kv-store is made for. It stops after a failed write or sync, and then needs
// somebody who replaces the disk. Clock drift is not among them, because leases are only promised for clocks
// whose speeds differ by less than 10%; config has as much of it as that allows.
var kinds = []fault.Kind{
	fault.Partition, fault.OneWay, fault.SlowLinks, fault.Loss, fault.Duplication, fault.Reordering, fault.Throttle,
	fault.Crash, fault.Kill, fault.Pause, fault.ClockJump, fault.SlowDisk, fault.RarePaths,
}

// Target returns a cluster of three nodes and three clients.
func Target() target.Target {
	t := target.Target{
		Name:   "raftkv",
		About:  "the code of raft-kv-store, unchanged, on the wasm engine: a replicated key-value store",
		Config: config,
		Setup:  setup(""),
		Limits: true,
	}
	for _, b := range bugs {
		b.Setup = setup(b.Name)
		t.Bugs = append(t.Bugs, b)
	}
	return t
}

func config() (sim.Config, error) {
	link := net.LAN()
	link.Loss, link.Reorder, link.Duplicate = 0.01, 0.01, 0.01
	network, err := net.New(net.Config{Default: link})
	if err != nil {
		return sim.Config{}, err
	}
	clocks, err := clock.New(clock.Config{MaxOffset: time.Second, MaxDrift: 40_000 * clock.PPM})
	if err != nil {
		return sim.Config{}, err
	}
	disks, err := disk.New(disk.HDD())
	if err != nil {
		return sim.Config{}, err
	}
	return sim.Config{MaxTime: time.Minute, Network: network, Clock: clocks, Disk: disks}, nil
}

func setup(bug string) target.Setup {
	return func(s *sim.Sim, gate *target.Gate) (target.Instance, error) {
		module, err := guests.Load("raftkv")
		if err != nil {
			return target.Instance{}, err
		}
		connections, err := bridge.Connections(s, tcp.Config{})
		if err != nil {
			return target.Instance{}, err
		}
		names := []string{"n0", "n1", "n2"}
		rules := newSafety(len(names))
		node, err := wasm.New(wasm.Config{
			Module: module, Args: append([]string{"raftkv", "node", bug}, names...), Dir: "/data",
			Calls:      map[string]wasm.Call{"raft.report": rules.call},
			Extensions: []func() wasm.Extension{connections},
		})
		if err != nil {
			return target.Instance{}, err
		}
		for _, name := range names {
			s.AddNode(name, node)
		}
		checks := invariant.New(s)
		for _, name := range invariants {
			checks.Always(name, func() error { return rules.broken[name] })
		}

		rec := history.NewRecorder(s.Now)
		client, err := wasm.New(wasm.Config{
			Module: module, Args: append([]string{"raftkv", "client", bug, end.String()}, names...),
			Extensions: []func() wasm.Extension{connections, bridge.Workload(rec, gate)},
		})
		if err != nil {
			return target.Instance{}, err
		}
		var clients []sim.NodeID
		for _, name := range []string{"ann", "bob", "cy"} {
			id := s.AddNode(name, client)
			clients = append(clients, id)
			if gate.Limited() {
				continue // it may have nothing to do after healing
			}
			checks.Progress(name+" gets answers after healing", healed, end-healed, func() int { return rec.Answered(int(id)) })
		}
		s.At(end+1500*time.Millisecond, "done", s.Stop)
		return target.Instance{
			Faults: fault.Profile{Clients: clients, End: healed, Kinds: kinds, MaxFaults: 8, MaxDown: 1, Aftershocks: 0.5},
			Checks: checks, Recorder: rec, Model: lincheck.KV(),
			Counters: func() []target.Counter {
				return append(target.CountOps(rec),
					target.Counter{Name: "terms with a leader", Value: rules.elections},
					target.Counter{Name: "entries committed", Value: rules.committedLen()},
					target.Counter{Name: "snapshots stored", Value: rules.snapshots},
					target.Counter{Name: "restarts", Value: rules.boots - len(names)},
					target.Counter{Name: "entries of unknown origin", Value: rules.gaps},
				)
			},
		}, nil
	}
}

// call is the host call with which the nodes report.
func (s *safety) call(ctx sim.Context, _ *wasm.Guest, req []byte) ([]byte, error) {
	var r witness.Report
	d := json.NewDecoder(bytes.NewReader(req))
	d.DisallowUnknownFields()
	if err := d.Decode(&r); err != nil {
		return nil, fmt.Errorf("raftkv: report: %w", err)
	}
	return nil, s.observe(ctx.ID(), r)
}
