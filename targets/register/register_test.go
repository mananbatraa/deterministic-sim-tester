package register

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/lincheck"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

const (
	healed = 10 * time.Second
	end    = 15 * time.Second
)

func config(t *testing.T, seed uint64) sim.Config {
	t.Helper()
	network, err := net.New(net.Config{Default: net.Hostile()})
	if err != nil {
		t.Fatal(err)
	}
	clocks, err := clock.New(clock.Config{MaxDrift: 100 * clock.PPM})
	if err != nil {
		t.Fatal(err)
	}
	return sim.Config{Seed: seed, MaxTime: time.Minute, Network: network, Clock: clocks}
}

// scenario sets up a server and three clients under random faults. The history
// is stored in *out when the clients are done.
func scenario(bug Bug, out *history.History) func(*sim.Sim) error {
	return func(s *sim.Sim) error {
		rec := history.NewRecorder(s.Now)
		server := s.AddNode("server", func(sim.NodeID) sim.Node { return NewServer(bug) })
		load := Workload{
			Keys: []string{"x", "y"}, Think: 100 * time.Millisecond,
			Retry: 150 * time.Millisecond, Timeout: time.Second, Until: end,
		}
		var clients []sim.NodeID
		for _, name := range []string{"ann", "bob", "cy"} {
			clients = append(clients, s.AddNode(name, func(sim.NodeID) sim.Node { return NewClient(bug, server, load, rec) }))
		}
		s.At(end+5*time.Second, "done", func() {
			*out = rec.History()
			s.Stop()
		})
		_, err := fault.Unleash(s, fault.Profile{Clients: clients, End: healed})
		return err
	}
}

func run(t *testing.T, seed uint64, bug Bug) (history.History, lincheck.Result, *sim.Sim) {
	t.Helper()
	s, err := sim.New(config(t, seed))
	if err != nil {
		t.Fatal(err)
	}
	var h history.History
	if err := scenario(bug, &h)(s); err != nil {
		t.Fatal(err)
	}
	if res := s.Run(); res.Failure != nil || res.Reason != sim.StopRequested {
		t.Fatalf("seed %d: stopped by %v: %v", seed, res.Reason, res.Failure)
	}
	res, err := lincheck.Check(lincheck.Register(Initial), h, lincheck.Options{})
	if err != nil {
		t.Fatalf("seed %d: %v", seed, err)
	}
	return h, res, s
}

func TestCorrectServerIsLinearizable(t *testing.T) {
	var ops, unknown, late, steps int
	var crashes, forgot uint64
	for seed := range uint64(300) {
		h, res, s := run(t, seed, None)
		if err := res.Err(); err != nil {
			var c *lincheck.Counterexample
			if errors.As(err, &c) {
				t.Fatalf("seed %d: %s", seed, c.Explain())
			}
			t.Fatalf("seed %d: %v", seed, err)
		}
		ops += len(h)
		for i := range h {
			if h[i].Outcome == history.Info {
				unknown++
			}
			if h[i].Outcome == history.OK && h[i].Invoke.At > healed {
				late++
			}
			if h[i].Pending() {
				t.Fatalf("seed %d: still waiting: %v", seed, &h[i])
			}
		}
		for _, p := range res.Parts {
			steps = max(steps, p.Steps)
		}
		crashes += s.Stats().Crashes
		for _, p := range s.BuggifyPoints() {
			forgot += p.Fired
		}
	}
	t.Logf("%d operations, %d with an unknown outcome, %d answered after healing; at most %d steps per key", ops, unknown, late, steps)
	// A test that never hits its faults proves nothing.
	if unknown < 500 || crashes < 100 || forgot < 100 || late < 300*30 {
		t.Errorf("too quiet: %d unknown, %d crashes, %d answers forgotten, %d late answers", unknown, crashes, forgot, late)
	}
}

func TestFindsEveryBug(t *testing.T) {
	const seeds = 300
	for _, bug := range Bugs() {
		t.Run(bug.String(), func(t *testing.T) {
			t.Parallel()
			found := 0
			for seed := range uint64(seeds) {
				_, res, _ := run(t, seed, bug)
				if res.Verdict == lincheck.Unknown {
					t.Errorf("seed %d: no verdict", seed)
				}
				if res.Verdict != lincheck.Illegal {
					continue
				}
				if found++; found == 1 {
					t.Logf("seed %d: %s", seed, res.Counterexample().Explain())
				}
			}
			t.Logf("%d of %d seeds find it", found, seeds)
			if found == 0 {
				t.Error("no seed finds the bug")
			}
		})
	}
}

// The same seed gives the same execution, the same history and the same verdict
// with the same evidence.
func TestRunsAreDeterministic(t *testing.T) {
	hashes := map[trace.Hash]bool{}
	for seed := range uint64(30) {
		var h history.History
		res, err := sim.CheckDeterminism(config(t, seed), scenario(NoDedup, &h))
		if err != nil {
			t.Fatal(err)
		}
		hashes[res.Hash] = true
		h1, r1, _ := run(t, seed, NoDedup)
		h2, r2, _ := run(t, seed, NoDedup)
		if !reflect.DeepEqual(h, h1) || !reflect.DeepEqual(h1, h2) || !reflect.DeepEqual(r1, r2) {
			t.Fatalf("seed %d: two runs differ", seed)
		}
	}
	if len(hashes) != 30 {
		t.Errorf("30 seeds gave %d executions", len(hashes))
	}
}

func TestMisuseFailsTheRun(t *testing.T) {
	load := Workload{Keys: []string{"x"}, Think: time.Millisecond, Retry: time.Second, Timeout: time.Second, Until: time.Second}
	for name, do := range map[string]func(s *sim.Sim){
		"garbage to the server": func(s *sim.Sim) {
			s.Invoke(0, 0, "garbage", func(ctx sim.Context, _ sim.Node) { ctx.Send(0, "garbage") })
		},
		"garbage to the client": func(s *sim.Sim) {
			s.Invoke(0, 1, "garbage", func(ctx sim.Context, _ sim.Node) { ctx.Send(1, "garbage") })
		},
		"unknown action": func(s *sim.Sim) {
			s.Invoke(0, 0, "dequeue", func(ctx sim.Context, _ sim.Node) {
				ctx.Send(0, Request{Seq: 1, Call: history.Call{Do: history.Dequeue}})
			})
		},
		"client restart": func(s *sim.Sim) {
			s.At(time.Millisecond, "crash", func() { s.Crash(1); s.Restart(1) })
		},
	} {
		s, err := sim.New(sim.Config{})
		if err != nil {
			t.Fatal(err)
		}
		rec := history.NewRecorder(s.Now)
		s.AddNode("server", func(sim.NodeID) sim.Node { return NewServer(None) })
		s.AddNode("client", func(sim.NodeID) sim.Node { return NewClient(None, 0, load, rec) })
		do(s)
		if res := s.Run(); res.Failure == nil || res.Failure.Kind != sim.FailAssertion {
			t.Errorf("%s: failure = %v", name, res.Failure)
		}
	}
}

func TestBugNames(t *testing.T) {
	seen := map[string]bool{None.String(): true}
	for _, b := range Bugs() {
		if seen[b.String()] || b.String() == "unknown" {
			t.Errorf("bug %d is called %q", b, b)
		}
		seen[b.String()] = true
	}
	if Bug(99).String() != "unknown" {
		t.Error("unknown bug has a name")
	}
}
