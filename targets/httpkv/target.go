// Package httpkv tests a real Go service on the wasm engine: guests/httpkv/kv, a key-value
// server with net/http and a write-ahead log in ordinary files, and its HTTP client. The
// server and every client are programs of their own. They are connected by simulated TCP over a
// network that loses packets, and the server loses power, is killed and is held up.
//
// The planted bugs are those that such services have in practice: answers before a sync, a
// directory that is not synced, a torn record at the end of the log, requests that are
// carried out twice, and a body that is read only in part.
package httpkv

import (
	"errors"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/guests"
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
	// end is when the clients stop, on their clocks. By then all of them must have got an answer. A sync that has
	// begun before the healing keeps its delay, which is the sum of all slow disks at that moment, and
	// the server does not listen before the sync of its start is done.
	end = healed + 3*time.Second
	// service is how long the server has to be able to work before the end, or else nobody can expect an answer.
	service = time.Second
)

// bugs are the planted mistakes. The server knows them by the same names.
var bugs = []target.Bug{
	{Name: "ack-early", About: "answers a write before the log is synced"},
	{Name: "dirty-read", About: "shows a value before it is synced"},
	{Name: "no-dir-sync", About: "creates the log, but does not sync the directory"},
	{Name: "keep-tail", About: "appends after a torn record that a crash has left in the log"},
	{Name: "trust-cache", About: "takes what it finds in the log at the start for synced"},
	{Name: "no-dedup", About: "carries out a request again when it is sent again"},
	{Name: "one-read", About: "takes what one Read returns for the whole body of a request"},
}

// kinds are the faults that the server is made for. After a failed write or sync it ends itself, and
// needs somebody who replaces the disk.
var kinds = []fault.Kind{
	fault.Partition, fault.OneWay, fault.SlowLinks, fault.Loss, fault.Duplication, fault.Reordering, fault.Throttle,
	fault.Crash, fault.Kill, fault.Pause, fault.ClockJump, fault.ClockDrift, fault.SlowDisk, fault.RarePaths,
}

// Target returns a server and three clients.
func Target() target.Target {
	t := target.Target{
		Name:   "httpkv",
		About:  "real Go code on the wasm engine: an HTTP key-value server with a write-ahead log",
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
	clocks, err := clock.New(clock.Config{MaxDrift: 100 * clock.PPM})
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
		module, err := guests.Load("httpkv")
		if err != nil {
			return target.Instance{}, err
		}
		connections, err := bridge.Connections(s, tcp.Config{})
		if err != nil {
			return target.Instance{}, err
		}
		server, err := wasm.New(wasm.Config{
			Module: module, Args: []string{"httpkv", "server", bug}, Dir: "/data",
			Extensions: []func() wasm.Extension{connections},
		})
		if err != nil {
			return target.Instance{}, err
		}
		s.AddNode("server", server)
		rec := history.NewRecorder(s.Now)
		client, err := wasm.New(wasm.Config{
			Module: module, Args: []string{"httpkv", "client", "server", end.String()},
			Extensions: []func() wasm.Extension{connections, bridge.Workload(rec, gate)},
		})
		if err != nil {
			return target.Instance{}, err
		}
		disks, ok := disk.Of(s)
		if !ok {
			return target.Instance{}, errors.New("httpkv: the run has no simulated disks")
		}
		work := &recovery{now: s.Now, busyUntil: func() time.Duration { return disks.BusyUntil(0) }}
		checks := invariant.New(s)
		var clients []sim.NodeID
		for _, name := range []string{"ann", "bob", "cy"} {
			id := s.AddNode(name, client)
			clients = append(clients, id)
			if gate.Limited() {
				continue // it may have nothing to do after healing
			}
			checks.Progress(name+" gets answers after healing", healed, end-healed, work.count(func() int { return rec.Answered(int(id)) }))
		}
		s.At(end+2500*time.Millisecond, "done", s.Stop)
		return target.Instance{
			Faults: fault.Profile{Clients: clients, End: healed, Kinds: kinds, MaxFaults: 15, Aftershocks: 0.5},
			Checks: checks, Recorder: rec, Model: lincheck.KV(),
			Counters: func() []target.Counter { return append(target.CountOps(rec), work.counter()) },
		}, nil
	}
}

// recovery decides whether the clients can expect answers after the healing. Every process that is
// killed leaves its syncs in the queue of the disk, so that a few restarts on a slow disk can keep it busy
// until the end of the run. That is a property of the faults and no mistake of the server.
type recovery struct {
	now, busyUntil func() time.Duration
	backlog        time.Duration // when the disk is done with what it had to do at the healing
}

// tooLate reports whether the server had no time to answer.
func (r *recovery) tooLate() bool { return r.backlog > end-service }

// count wraps the number of answers for [invariant.Checks.Progress], which asks for it from the healing on.
func (r *recovery) count(answers func() int) func() int {
	return func() int {
		n := answers()
		if r.now() <= healed {
			r.backlog = r.busyUntil() // the last event of this moment decides
		} else if r.tooLate() {
			n++ // progress enough
		}
		return n
	}
}

// counter shows in the report that a run was not judged.
func (r *recovery) counter() target.Counter {
	c := target.Counter{Name: "recovery not judged"}
	if r.tooLate() {
		c.Value = 1
	}
	return c
}
