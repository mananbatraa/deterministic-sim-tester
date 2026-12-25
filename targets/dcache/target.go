// Package dcache tests another real system on the wasm engine: https://github.com/mananbatraa/distributed-cache, a
// cache that speaks the protocol of Redis. Five nodes in two shards and three clients that use its Go SDK are
// programs of their own (guests/dcache), and nothing in the code of the project was changed for it.
//
// A cache may forget, and this one says so: replication is asynchronous, and after a partition one side loses
// its writes. A history with faults in it is therefore not linearizable, and that is no bug. The harness
// checks what is promised nevertheless: see rules. After the faults have healed and the
// cluster has settled, nothing excuses a wrong answer any more, and from then on the history must be linearizable.
package dcache

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/guests"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sim/tcp"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets/dcache/report"
	"github.com/mananbatraa/deterministic-sim-tester/wasm"
	"github.com/mananbatraa/deterministic-sim-tester/wasm/bridge"
)

const (
	// healed is when all faults have ended. A dead node is noticed after 3 s and replaced after another one, so the
	// faults need some time to show effects.
	healed = 8 * time.Second
	// quiet is when the clients pause.
	quiet = healed + time.Second
	// settled is when the cluster must be whole again, and when the clients go on. Nodes that have lost each other
	// meet again at the next contact with a seed, which is every 5 s, and a replica can wait another 5 s before it
	// calls its primary again.
	settled = healed + 13*time.Second
	// end is when the clients stop, and done when the replicas must have everything.
	end  = settled + 2*time.Second
	done = end + 2*time.Second

	epoch = 1_767_225_600_000 // 2026-01-01, when the clocks of the simulator begin, in Unix milliseconds
)

// Names of the invariants.
const (
	oneCluster = "one cluster after healing"
	replicas   = "replicas have what their primary has"
	lastCopy   = "the last copy of a key is not thrown away"
	noOldValue = "a replaced value does not come back"
	noExpired  = "expired values are gone"
	noInvented = "values were written"
	handedOver = "a shutdown loses nothing"
)

// bugs are the planted mistakes, and those that were found. The programs know them by the same names.
var bugs = []target.Bug{
	{Name: report.ReadReplicas, About: "clients take what a replica says for the latest value"},
	{Name: report.NearCache, About: "clients keep values for 200 ms without asking whether they have changed"},
	{Name: report.Evicts, About: "nodes have too little memory for their keys"},
	{Name: report.HastyDetector, About: "nodes that were silent for 600 ms are declared dead"},
	{Name: report.Published, About: "distributed-cache before the mistakes in docs/findings.md were fixed"},
	{Name: report.Restarts, About: "the same before those were fixed that lose data in planned restarts"},
}

// kinds are the faults that distributed-cache is made for. It has no disk, and it needs clocks that agree.
var kinds = []fault.Kind{
	fault.Partition, fault.OneWay, fault.SlowLinks, fault.Loss, fault.Duplication, fault.Reordering,
	fault.Crash, fault.Shutdown, fault.Pause,
}

// Target returns a cluster of five nodes and three clients.
func Target() target.Target {
	t := target.Target{
		Name:   "dcache",
		About:  "the code of distributed-cache, unchanged, on the wasm engine: a sharded cache with failover",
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
	link.Loss, link.Reorder, link.Duplicate = 0.001, 0.01, 0.01
	network, err := net.New(net.Config{Default: link})
	if err != nil {
		return sim.Config{}, err
	}
	return sim.Config{MaxTime: time.Minute, Network: network}, nil
}

func setup(bug string) target.Setup {
	return func(s *sim.Sim, gate *target.Gate) (target.Instance, error) {
		program := "dcache"
		if bug == report.Published || bug == report.Restarts {
			program += "@" + bug // see the module files in guests/dcache
		}
		module, err := guests.Load(program)
		if err != nil {
			return target.Instance{}, err
		}
		connections, err := bridge.Connections(s, tcp.Config{})
		if err != nil {
			return target.Instance{}, err
		}
		r := newRules(report.Layout)
		node, err := wasm.New(wasm.Config{
			Module: module, Args: []string{"dcache", "node", bug},
			Calls: map[string]wasm.Call{
				report.State: func(ctx sim.Context, _ *wasm.Guest, req []byte) ([]byte, error) {
					return nil, r.take(s.Name(ctx.ID()), s.Now(), req)
				},
			},
			Extensions: []func() wasm.Extension{connections},
		})
		if err != nil {
			return target.Instance{}, err
		}
		var nodes []sim.NodeID
		for _, m := range report.Layout {
			nodes = append(nodes, s.AddNode(m.Name, node))
		}
		follow(s, nodes, r)

		rec := history.NewRecorder(s.Now)
		client, err := wasm.New(wasm.Config{
			Module: module, Args: []string{"dcache", "client", bug, quiet.String(), settled.String(), end.String()},
			Extensions: []func() wasm.Extension{connections, bridge.Workload(rec, gate)},
		})
		if err != nil {
			return target.Instance{}, err
		}
		checks := invariant.New(s)
		var clients []sim.NodeID
		for _, name := range []string{"ann", "bob", "cy"} {
			id := s.AddNode(name, client)
			clients = append(clients, id)
			if !gate.Limited() {
				checks.Progress(name+" gets answers after healing", settled, end-settled, func() int { return rec.Answered(int(id)) })
			}
		}

		checks.Settles(oneCluster, healed, settled-healed, r.agreed)
		checks.Settles(replicas, end, time.Second, func() error { return r.replicated(epoch + s.Now().Milliseconds()) })
		checks.Always(lastCopy, func() error { return r.lost })
		judgements := map[string]error{}
		for _, name := range []string{noOldValue, noExpired, noInvented, handedOver} {
			checks.Always(name, func() error { return judgements[name] })
		}
		s.At(done-time.Millisecond, "judge", func() {
			h := rec.History()
			judgements[noOldValue] = r.overwritten(h)
			judgements[noExpired] = r.expired(h)
			judgements[noInvented] = invented(h)
			judgements[handedOver] = r.vanished(h)
		})
		s.At(done, "done", s.Stop)

		return target.Instance{
			Faults: fault.Profile{Clients: clients, Start: 2 * time.Second, End: healed, Kinds: kinds, MaxFaults: 4, MaxDown: 1},
			Checks: checks, Recorder: rec, Model: cache(),
			Counters: func() []target.Counter {
				migrated := 0
				for _, shard := range r.shards() {
					migrated += len(r.complete[shard])
				}
				return append(target.CountOps(rec),
					target.Counter{Name: "failovers", Value: r.failovers},
					target.Counter{Name: "shutdowns completed", Value: r.shutdowns},
					target.Counter{Name: "restarts", Value: int(s.Stats().Boots) - len(s.Nodes())},
					target.Counter{Name: "keys on all nodes of a shard", Value: migrated},
				)
			},
		}, nil
	}
}

// follow tells the rules about crashes and other trouble.
func follow(s *sim.Sim, nodes []sim.NodeID, r *rules) {
	up := make([]bool, len(nodes))
	network, _ := s.Network().(*net.Network) // see config
	s.AfterEvent("trouble", func() error {
		faults := network.InForce()
		trouble := len(faults) > 0
		cut := slices.ContainsFunc(faults, func(f net.Fault) bool { return !harmless(&f) })
		for i, id := range nodes {
			// One event can kill a node and restart it, which then boots in the next one.
			now, ended := s.Status(id) == sim.StatusUp, false
			if g, ok := s.Node(id).(*wasm.Guest); ok && now {
				_, ended = g.Exited()
				now = !ended
			}
			switch {
			case up[i] && ended:
				r.left(s.Name(id))
			case up[i] && !now:
				r.down(s.Name(id), s.Now())
			}
			up[i] = now
			trouble, cut = trouble || s.Paused(id), cut || s.Paused(id)
		}
		if trouble {
			r.trouble(s.Now(), 10*time.Millisecond)
		}
		if cut {
			r.cut(s.Now(), 10*time.Millisecond)
		}
		return nil
	})
}

// take reads a report.
func (r *rules) take(name string, now time.Duration, data []byte) error {
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	var rep report.Report
	if err := d.Decode(&rep); err != nil {
		return fmt.Errorf("dcache: report: %w", err)
	}
	return r.observe(name, now, &rep)
}
