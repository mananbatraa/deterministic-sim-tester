package shrink

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// firstFailure returns the first failing seed of a planted bug. Searching for it
// takes long with the race detector, so the known bugs come with their seeds.
func firstFailure(t *testing.T, tgt *target.Target, bug string) target.Repro {
	t.Helper()
	o := sweep.Options{Spec: target.Spec{Bug: bug}, Seeds: 1000, StopAfter: 1}
	if k, ok := known[tgt.Name+"/"+bug]; ok && tgt.Name != "pool" && tgt.Name != "httpkv" { // whose seeds depend on the version of Go
		o.Spec.Seed, o.Seeds = k.seed, 1
	}
	if tgt.Name == "httpkv" {
		// The bug needs no faults. Removing them, which pool shows for a real program, would
		// take ten minutes with the race detector.
		o.Spec.Load.Ops, o.Spec.Plan = 20, &fault.Plan{}
	}
	var r target.Repro
	sum, err := sweep.Run(context.Background(), tgt, o, func(rep *target.Report) error {
		if rep.Failure != nil {
			r = rep.Repro()
		}
		return nil
	})
	if err != nil || sum.Failed != 1 {
		t.Fatalf("%d failures from seed %d on, %v", sum.Failed, o.Spec.Seed, err)
	}
	return r
}

func find(t *testing.T, name string) *target.Target {
	t.Helper()
	tgt, err := targets.Find(name)
	if err != nil {
		t.Fatal(err)
	}
	return tgt
}

func text(t *testing.T, r *target.Repro) string {
	t.Helper()
	var b bytes.Buffer
	if err := r.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// limits are the first seed that finds a bug, and upper bounds for faults, rare paths
// and operations: with that seed, and with the choice of 100 others.
type limits struct {
	seed         uint64
	keep, reseed [3]int
}

// These are what the shrinker reaches today. A change that makes a number larger
// needs a good reason.
var known = map[string]limits{
	"abd/no-write-back":        {2, [3]int{0, 0, 38}, [3]int{0, 0, 5}},
	"abd/small-quorum":         {0, [3]int{0, 0, 7}, [3]int{0, 0, 2}},
	"abd/wall-clock":           {0, [3]int{0, 0, 5}, [3]int{0, 0, 4}},
	"abd/ack-before-store":     {11, [3]int{1, 0, 4}, [3]int{1, 0, 4}},
	"abd/shared-tag":           {309, [3]int{8, 0, 51}, [3]int{8, 0, 51}},
	"election/forget-vote":     {105, [3]int{2, 0, 0}, [3]int{2, 0, 0}},
	"election/count-twice":     {8, [3]int{0, 1, 0}, [3]int{0, 1, 0}},
	"election/stale-vote":      {27, [3]int{0, 1, 0}, [3]int{0, 1, 0}},
	"election/forget-own-vote": {8, [3]int{0, 1, 0}, [3]int{0, 1, 0}},
	// The program is built with the Go that runs the test, as that of pool is.
	"httpkv/one-read":    {0, [3]int{1, 0, 8}, [3]int{1, 0, 8}},
	"lease/no-fencing":   {2, [3]int{0, 1, 6}, [3]int{0, 1, 3}},
	"lease/fence-writes": {438, [3]int{1, 0, 5}, [3]int{1, 0, 5}},
	"lease/forget-fence": {202, [3]int{1, 1, 11}, [3]int{1, 1, 11}},
	"lease/forget-token": {2, [3]int{1, 0, 2}, [3]int{1, 0, 2}},
	// The program is built with the Go that runs the test, and another version makes other
	// choices, so these are not as sharp and have no seed.
	"pool/late-count":    {0, [3]int{1, 0, 0}, [3]int{0, 0, 0}},
	"pool/ghost-waiter":  {0, [3]int{1, 0, 0}, [3]int{0, 0, 0}},
	"pool/lost-grant":    {0, [3]int{2, 0, 0}, [3]int{0, 0, 0}},
	"pool/failed-dial":   {0, [3]int{1, 0, 0}, [3]int{0, 0, 0}},
	"pool/quiet-discard": {0, [3]int{1, 0, 0}, [3]int{0, 0, 0}},

	"register/write-behind":       {9, [3]int{1, 0, 3}, [3]int{1, 0, 3}},
	"register/no-dedup":           {0, [3]int{0, 0, 9}, [3]int{0, 0, 1}},
	"register/forget-sessions":    {65, [3]int{1, 0, 97}, [3]int{1, 0, 1}},
	"register/cached-reads":       {19, [3]int{1, 0, 16}, [3]int{0, 0, 3}},
	"register/timeout-is-failure": {1, [3]int{1, 0, 5}, [3]int{1, 0, 5}},
	"wal/ack-before-sync":         {2, [3]int{1, 0, 2}, [3]int{1, 0, 1}},
	"wal/no-dir-sync":             {0, [3]int{0, 0, 1}, [3]int{0, 0, 1}},
	"wal/no-checksum":             {2, [3]int{2, 0, 1}, [3]int{2, 0, 1}},
	"wal/retry-sync":              {9, [3]int{1, 0, 2}, [3]int{1, 0, 2}},
	"wal/trust-cache":             {9, [3]int{1, 0, 2}, [3]int{1, 0, 2}},
	"wal/keep-partial":            {0, [3]int{1, 0, 3}, [3]int{1, 0, 3}},
}

func TestEveryPlantedBugBecomesSmall(t *testing.T) {
	for _, tgt := range targets.All() {
		for _, bug := range tgt.BugNames() {
			if tgt.Name == "httpkv" && bug != "one-read" {
				continue // a run takes 100 times as long as one of the others
			}
			if tgt.Name == "raftkv" || tgt.Name == "dcache" {
				continue // and here 500 times; it is an ordinary target for the shrinker
			}
			t.Run(tgt.Name+"/"+bug, func(t *testing.T) {
				t.Parallel()
				repro := firstFailure(t, &tgt, bug)
				before := text(t, &repro)
				bounds, ok := known[tgt.Name+"/"+bug]
				if !ok {
					t.Error("add this bug to the list of known sizes")
				}
				options := []Options{{Workers: 1}, {Seeds: 100, Workers: 7}}
				if tgt.Name == "httpkv" {
					options = []Options{{Workers: 4}}
				}
				for _, o := range options {
					res, err := Run(context.Background(), &tgt, repro, o)
					if err != nil {
						t.Fatal(err)
					}
					t.Logf("%d seeds, %d runs: %v => %v", o.Seeds, res.Runs, res.Before, res.After)
					limit := bounds.keep
					if o.Seeds > 0 {
						limit = bounds.reseed
					} else if res.Repro.Spec.Seed != repro.Spec.Seed {
						t.Error("the seed changed")
					}
					if res.After.Faults > limit[0] || res.After.RarePaths > limit[1] || ok && res.After.Ops > limit[2] {
						t.Errorf("larger than %v", limit)
					}
					checkResult(t, &tgt, repro, res)
				}
				if text(t, &repro) != before {
					t.Error("the repro that was given has changed")
				}
			})
		}
	}
}

// checkResult checks everything that Result promises.
func checkResult(t *testing.T, tgt *target.Target, given target.Repro, res Result) {
	t.Helper()
	if !res.Minimal || res.Runs == 0 || res.Runs > DefaultMaxRuns {
		t.Errorf("%d runs, minimal: %v", res.Runs, res.Minimal)
	}
	if res.After.Compare(res.Before) > 0 || res.After != Measure(&res.Report) {
		t.Errorf("size %+v, before %+v, measured %+v", res.After, res.Before, Measure(&res.Report))
	}
	if res.Repro.Expect.Oracle != given.Expect.Oracle || res.Repro.Spec.Bug != given.Spec.Bug || res.Repro.Target != given.Target {
		t.Errorf("another failure: %+v", res.Repro)
	}

	// The file leads to the same execution.
	back, err := target.ReadRepro(strings.NewReader(text(t, &res.Repro)))
	if err != nil {
		t.Fatal(err)
	}
	outcome := func(change func(spec *target.Spec)) target.Report {
		t.Helper()
		spec := back.Spec
		plan := spec.Plan.Clone()
		spec.Plan = &plan
		change(&spec)
		rep, err := target.Execute(tgt, spec, target.Options{})
		if err != nil {
			t.Fatal(err)
		}
		return rep
	}
	if rep := outcome(func(*target.Spec) {}); back.Compare(&rep) != target.MatchExact {
		t.Errorf("the file replays as %s %v", rep.Outcome, rep.Failure)
	}
	// It is the bug that fails, and not the smaller workload.
	if rep := outcome(func(spec *target.Spec) { spec.Bug = "" }); rep.Outcome != target.Pass {
		t.Errorf("the correct version ends with %s: %v %v", rep.Outcome, rep.Failure, rep.Undecided)
	}

	// Nothing can be left out.
	needed := func(what string, change func(spec *target.Spec)) {
		t.Helper()
		if rep := outcome(change); rep.Failure != nil && rep.Failure.Oracle == given.Expect.Oracle {
			t.Errorf("fails without %s, too", what)
		}
	}
	plan := back.Spec.Plan
	for i := range plan.Faults {
		needed(plan.Faults[i].String(), func(spec *target.Spec) { spec.Plan.Faults = slices.Delete(spec.Plan.Faults, i, i+1) })
		at := placesOf(&plan.Faults[i], len(res.Report.Nodes))
		for j := range at {
			if len(at) > 1 {
				needed("a place of "+plan.Faults[i].String(), func(spec *target.Spec) {
					setPlaces(&spec.Plan.Faults[i], slices.Delete(slices.Clone(at), j, j+1))
				})
			}
		}
	}
	if b := plan.Buggify; b != nil {
		for i, name := range b.Only {
			needed(name, func(spec *target.Spec) {
				if len(b.Only) == 1 {
					spec.Plan.Buggify = nil
				} else {
					spec.Plan.Buggify.Only = slices.Delete(slices.Clone(b.Only), i, i+1)
				}
			})
		}
	}
	for n := 1; n <= res.Report.Ops; n++ {
		if i, skipped := slices.BinarySearch(back.Spec.Load.Skip, n); !skipped {
			needed("an operation", func(spec *target.Spec) { spec.Load.Skip = slices.Insert(slices.Clone(spec.Load.Skip), i, n) })
		}
	}
	if !slices.IsSortedFunc(plan.Faults, func(a, b fault.Fault) int { return int(a.At - b.At) }) {
		t.Error("the faults are not in order of time")
	}
}

func TestWorkersDoNotMatter(t *testing.T) {
	for _, name := range []string{"abd/ack-before-store", "lease/no-fencing", "wal/keep-partial", "register/cached-reads"} {
		tname, bug, _ := strings.Cut(name, "/")
		tgt := find(t, tname)
		repro := firstFailure(t, tgt, bug)
		for _, maxRuns := range []int{0, 60} {
			var want string
			var steps []int
			for _, workers := range []int{1, 3, 16} {
				var now []int
				res, err := Run(context.Background(), tgt, repro, Options{
					Workers: workers, Seeds: 20, MaxRuns: maxRuns,
					Progress: func(runs int, _ Size) { now = append(now, runs) },
				})
				if err != nil {
					t.Fatal(err)
				}
				got := text(t, &res.Repro)
				if workers == 1 {
					want, steps = got, now
				}
				if got != want || !slices.Equal(now, steps) {
					t.Errorf("%s with %d workers and %d runs:\n%s\nwith one:\n%s", name, workers, maxRuns, got, want)
				}
			}
		}
	}
}

// A larger budget goes further on the same way.
func TestBudget(t *testing.T) {
	tgt := find(t, "lease")
	repro := firstFailure(t, tgt, "forget-token")
	full, err := Run(context.Background(), tgt, repro, Options{})
	if err != nil {
		t.Fatal(err)
	}
	last := full.Before
	for maxRuns := 1; maxRuns <= full.Runs+1; maxRuns++ {
		if maxRuns > 40 && maxRuns < full.Runs-1 && maxRuns%8 != 0 {
			continue
		}
		res, err := Run(context.Background(), tgt, repro, Options{MaxRuns: maxRuns})
		if err != nil {
			t.Fatal(err)
		}
		if res.Runs != min(maxRuns, full.Runs) || res.After.Compare(last) > 0 {
			t.Fatalf("budget %d: %d runs, size %v after %v", maxRuns, res.Runs, res.After, last)
		}
		if res.Minimal != (maxRuns >= full.Runs) {
			t.Fatalf("budget %d of %d: minimal %v", maxRuns, full.Runs, res.Minimal)
		}
		last = res.After
	}
	if last != full.After {
		t.Errorf("%v with a budget that is enough, %v without a limit", last, full.After)
	}
}

func TestProgress(t *testing.T) {
	tgt := find(t, "wal")
	runs := 0
	var last Size
	res, err := Run(context.Background(), tgt, firstFailure(t, tgt, "retry-sync"), Options{Progress: func(n int, s Size) {
		if runs > 0 && (n <= runs || s.Compare(last) >= 0) {
			t.Errorf("after %d runs %v, then after %d runs %v", runs, last, n, s)
		}
		runs, last = n, s
	}})
	if err != nil || last != res.After || runs > res.Runs {
		t.Errorf("the last step is %v after %d runs, the result %v after %d, %v", last, runs, res.After, res.Runs, err)
	}
}

func TestCancel(t *testing.T) {
	tgt := find(t, "abd")
	repro := firstFailure(t, tgt, "shared-tag")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	steps := 0
	res, err := Run(ctx, tgt, repro, Options{Progress: func(int, Size) {
		if steps++; steps == 5 {
			cancel()
		}
	}})
	if !errors.Is(err, context.Canceled) || steps != 5 || res.Minimal || res.After.Compare(res.Before) >= 0 {
		t.Fatalf("after %d steps %v => %v, %v", steps, res.Before, res.After, err)
	}
	rep, err := target.Execute(tgt, res.Repro.Spec, target.Options{})
	if err != nil || res.Repro.Compare(&rep) != target.MatchExact {
		t.Errorf("what was found by then does not fail: %v %v", rep.Outcome, err)
	}
	res, err = Run(ctx, tgt, repro, Options{})
	if !errors.Is(err, context.Canceled) || res.Runs != 0 || res.Repro.Expect.Oracle != repro.Expect.Oracle {
		t.Errorf("cancelled before it began: %d runs, %v", res.Runs, err)
	}
}

// Listing the rare paths that were active is the same run.
func TestListedRarePathsAreTheSameRun(t *testing.T) {
	for _, tgt := range targets.All() {
		if tgt.Name == "dcache" {
			continue // has no rare paths
		}
		same := 0
		seeds := uint64(40)
		if tgt.Name == "httpkv" {
			seeds = 8 // as above
		}
		for seed := range seeds {
			if tgt.Name == "raftkv" && same == 1 {
				break // one takes as long as all of the others
			}
			run, err := target.New(&tgt, target.Spec{Seed: seed, Kinds: []fault.Kind{fault.RarePaths, fault.Crash}}, target.Options{})
			if err != nil {
				t.Fatal(err)
			}
			rep, err := run.Finish()
			if err != nil {
				t.Fatal(err)
			}
			var names []string
			for _, p := range run.Sim().BuggifyPoints() {
				if p.Active {
					names = append(names, p.Name)
				}
			}
			if len(names) == 0 {
				continue
			}
			spec := rep.Spec
			plan := spec.Plan.Clone()
			spec.Plan = &plan
			plan.Buggify.Activate, plan.Buggify.Only = 0, names
			again, err := target.Execute(&tgt, spec, target.Options{})
			if err != nil {
				t.Fatal(err)
			}
			if again.Result.Hash != rep.Result.Hash {
				t.Errorf("%s, seed %d: another run", tgt.Name, seed)
			}
			same++
		}
		if same == 0 && tgt.Name != "wal" && tgt.Name != "pool" { // these have none
			t.Errorf("%s: no seed has rare paths", tgt.Name)
		}
	}
}

// idle is a node that does nothing.
type idle struct{}

func (idle) Start(sim.Context)                            {}
func (idle) Receive(sim.Context, sim.NodeID, sim.Message) {}
func (idle) Timer(sim.Context, sim.TimerID, string)       {}

// overlap is a target that fails when node 1 is down while node 3 is frozen, after
// 2 s. What is needed for that is known exactly.
func overlap() *target.Target {
	setup := func(s *sim.Sim, _ *target.Gate) (target.Instance, error) {
		for range 5 {
			s.AddNode("node", func(sim.NodeID) sim.Node { return idle{} })
		}
		s.AfterEvent("not both", func() error {
			if s.Now() >= 2*time.Second && s.Status(1) == sim.StatusDown && s.Paused(3) {
				return errors.New("node 1 is down and node 3 is frozen")
			}
			return nil
		})
		return target.Instance{Faults: fault.Profile{End: 10 * time.Second}}, nil
	}
	return &target.Target{
		Name: "overlap", About: "fails if two faults overlap", Setup: setup,
		Config: func() (sim.Config, error) { return sim.Config{}, nil },
	}
}

func TestFindsExactlyWhatIsNeeded(t *testing.T) {
	const s = time.Second
	tgt := overlap()
	all := []sim.NodeID{0, 1, 2, 3, 4}
	plan := &fault.Plan{Heal: 10 * s, Faults: []fault.Fault{
		{At: s, For: s, Crash: []sim.NodeID{0, 2}},
		{At: 5 * s, Pause: all},
		{At: 5*s + 123456789, For: 3 * s, Kill: []sim.NodeID{0, 1, 2}},
		{At: 2 * s, For: 2 * s, Pause: []sim.NodeID{3}},
		{At: 6 * s, For: s, Crash: []sim.NodeID{4}},
	}}
	rep, err := target.Execute(tgt, target.Spec{Plan: plan}, target.Options{})
	if err != nil || rep.Failure == nil {
		t.Fatalf("%v %v", rep.Outcome, err)
	}
	res, err := Run(context.Background(), tgt, rep.Repro(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := res.Repro.Spec.Plan
	if len(got.Faults) != 2 || res.After.Places != 2 || !res.Minimal {
		t.Fatalf("plan:\n%v", got)
	}
	for _, f := range got.Faults {
		if len(f.Kill)+len(f.Crash) > 0 && !slices.Equal(slices.Concat(f.Kill, f.Crash), []sim.NodeID{1}) ||
			len(f.Pause) > 0 && !slices.Equal(f.Pause, []sim.NodeID{3}) {
			t.Errorf("%v", f)
		}
	}
	if at := res.Report.Failure.At; at < 2*s || at > 2*s+100*time.Millisecond || got.Heal > 2*s+200*time.Millisecond {
		t.Errorf("it fails at %v, although 2s is enough:\n%v", at, got)
	}
}

// late is a target that fails when a message from node 0 to node 1 takes more than
// 300 ms, and the wall clock of node 0 is more than 2 s slow.
func late() *target.Target {
	setup := func(s *sim.Sim, _ *target.Gate) (target.Instance, error) {
		for range 3 {
			s.AddNode("node", func(sim.NodeID) sim.Node { return &stamp{} })
		}
		return target.Instance{Faults: fault.Profile{End: 10 * time.Second}}, nil
	}
	return &target.Target{
		Name: "late", About: "fails if a message is late", Setup: setup,
		Config: func() (sim.Config, error) {
			network, err := net.New(net.Config{Default: net.LAN()})
			if err != nil {
				return sim.Config{}, err
			}
			clocks, err := clock.New(clock.Config{})
			return sim.Config{Network: network, Clock: clocks, MaxTime: 11 * time.Second}, err
		},
	}
}

// stamp sends the time every 50 ms from node 0 to the others.
type stamp struct{}

func (*stamp) Start(ctx sim.Context) { ctx.SetTimer(50*time.Millisecond, "") }
func (*stamp) Timer(ctx sim.Context, _ sim.TimerID, _ string) {
	if ctx.ID() == 0 {
		off := ctx.Wall().Sub(sim.Epoch) - ctx.Now()
		for _, to := range []sim.NodeID{1, 2} {
			ctx.Send(to, [2]time.Duration{ctx.Now(), off})
		}
		ctx.SetTimer(50*time.Millisecond, "")
	}
}
func (*stamp) Receive(ctx sim.Context, _ sim.NodeID, m sim.Message) {
	v := m.([2]time.Duration)
	if ctx.ID() == 1 && ctx.Now()-v[0] > 300*time.Millisecond && v[1] < -2*time.Second {
		ctx.Failf("late")
	}
}

// Faults do no more than they must, and no harder.
func TestWeakensFaults(t *testing.T) {
	const s = time.Second
	tgt := late()
	plan := &fault.Plan{Heal: 10 * s, Faults: []fault.Fault{
		{At: s, Net: &net.Fault{Everywhere: true, Delay: 3 * s, Jitter: 100 * time.Millisecond, Duplicate: 0.5, Reorder: 1, ReorderDelay: s}},
		{At: s, Clock: &clock.Fault{Nodes: []sim.NodeID{0, 2}, Jump: -time.Hour, Drift: 100 * clock.PPM}},
	}}
	rep, err := target.Execute(tgt, target.Spec{Plan: plan}, target.Options{})
	if err != nil || rep.Failure == nil {
		t.Fatalf("%v %v", rep.Outcome, err)
	}
	res, err := Run(context.Background(), tgt, rep.Repro(), Options{})
	if err != nil {
		t.Fatal(err)
	}
	got := res.Repro.Spec.Plan
	if res.After.Faults != 2 || res.After.Places != 2 || res.After.Effects != 2 || !res.Minimal {
		t.Fatalf("%v:\n%v", res.After, got)
	}
	for _, f := range got.Faults {
		if n := f.Net; n != nil {
			// Any of the three delays will do.
			if d := n.Delay + n.Jitter + n.ReorderDelay; d < 290*time.Millisecond || d > 400*time.Millisecond || n.Links[0] != (net.Link{From: 0, To: 1}) {
				t.Errorf("%v", f)
			}
		} else if j := f.Clock.Jump; j >= -2*s || j < -2100*time.Millisecond || f.Clock.Nodes[0] != 0 {
			t.Errorf("%v", f)
		}
	}
	if got.Heal > 2*s {
		t.Errorf("the plan heals at %v", got.Heal)
	}
}

func TestTry(t *testing.T) {
	tgt := overlap()
	down := fault.Fault{At: 3 * time.Second, Crash: []sim.NodeID{1}}
	frozen := fault.Fault{At: 3 * time.Second, Pause: []sim.NodeID{3}}
	useless := fault.Fault{At: 3 * time.Second, Pause: []sim.NodeID{2}}
	spec := func(faults ...fault.Fault) target.Spec {
		return target.Spec{Plan: &fault.Plan{Heal: 10 * time.Second, Faults: faults}}
	}
	s := &search{
		ctx: context.Background(), t: tgt, o: Options{MaxRuns: 7, Workers: 2},
		oracle: "invariant: not both", refused: map[string]bool{},
	}
	base, _, err := s.first(spec(down, frozen, useless))
	if err != nil {
		t.Fatal(err)
	}
	s.accept(base)
	for _, step := range []struct {
		name      string
		cands     []target.Spec
		want      int
		runs      int
		exhausted bool
	}{
		{"fails, but is larger", []target.Spec{spec(down, frozen, useless, useless)}, -1, 1, false},
		{"passes", []target.Spec{spec(down), spec(frozen)}, -1, 3, false},
		{"was tried before", []target.Spec{spec(down), spec(frozen)}, -1, 3, false},
		{"the first of two", []target.Spec{spec(down), spec(useless), spec(down, frozen), spec(frozen, down)}, 2, 5, false},
		{"is the same", []target.Spec{spec(down, frozen)}, -1, 6, false},
		{"too many", []target.Spec{spec(), spec(useless, useless)}, -1, 7, true},
		{"after the end", []target.Spec{spec(down, frozen)}, -1, 7, true},
	} {
		if got := s.try(step.cands); got != step.want || s.runs != step.runs || s.exhausted != step.exhausted {
			t.Errorf("%s: %d after %d runs, exhausted: %v; %v", step.name, got, s.runs, s.exhausted, s.err)
		}
	}
	if s.size.Faults != 2 {
		t.Errorf("the best has %v", s.size)
	}
}

func TestErrors(t *testing.T) {
	tgt := find(t, "abd")
	good := firstFailure(t, tgt, "small-quorum")
	broken := *tgt
	runs := 0
	broken.Bugs = slices.Clone(broken.Bugs)
	for i := range broken.Bugs {
		setup := tgt.Bugs[i].Setup
		broken.Bugs[i].Setup = func(s *sim.Sim, g *target.Gate) (target.Instance, error) {
			if runs++; runs > 1 {
				return target.Instance{}, errors.New("out of order")
			}
			return setup(s, g)
		}
	}
	leaky := *tgt
	leaky.Bugs = slices.Clone(leaky.Bugs)
	boots := 0
	for i := range leaky.Bugs {
		setup := tgt.Bugs[i].Setup
		leaky.Bugs[i].Setup = func(s *sim.Sim, g *target.Gate) (target.Instance, error) {
			boots++
			n := boots
			s.At(0, "leak", func() { s.EndFault(s.BeginFault("leak", strings.Repeat("x", n))) })
			return setup(s, g)
		}
	}
	for _, tt := range []struct {
		name   string
		tgt    *target.Target
		change func(r *target.Repro, o *Options)
		want   string
	}{
		{"runs", tgt, func(_ *target.Repro, o *Options) { o.MaxRuns = -1 }, "cannot be negative"},
		{"workers", tgt, func(_ *target.Repro, o *Options) { o.Workers = -1 }, "cannot be negative"},
		{"seeds", tgt, func(_ *target.Repro, o *Options) { o.Seeds = -1 }, "cannot be negative"},
		{"trace", tgt, func(_ *target.Repro, o *Options) { o.Run.Trace = &trace.Recorder{} }, "cannot be traced"},
		{"twice", tgt, func(_ *target.Repro, o *Options) { o.Run.CheckDeterminism = true }, "not deterministic"},
		{"determinism", tgt, func(r *target.Repro, _ *Options) { r.Expect.Oracle = target.OracleDeterminism }, "not deterministic"},
		{"target", find(t, "wal"), func(*target.Repro, *Options) {}, `for "abd" and not for "wal"`},
		{"plan", tgt, func(r *target.Repro, _ *Options) { r.Spec.Plan = nil }, "no explicit plan"},
		{"bug", tgt, func(r *target.Repro, _ *Options) { r.Spec.Bug = "none-such" }, "no bug"},
		{"passes", tgt, func(r *target.Repro, _ *Options) { r.Spec.Bug = "" }, "outcome pass"},
		{"expects a pass", tgt, func(r *target.Repro, _ *Options) { r.Expect = target.Expectation{Outcome: target.Pass} }, "does not fail"},
		{"other oracle", tgt, func(r *target.Repro, _ *Options) { r.Expect.Oracle = "panic" }, `a failure by "panic", and there is linearizability`},
		{"broken target", &broken, func(*target.Repro, *Options) {}, "out of order"},
		{"not deterministic", &leaky, func(_ *target.Repro, o *Options) { o.Workers = 1 }, "ends differently when it is repeated"},
	} {
		r, o := good, Options{Workers: 1}
		tt.change(&r, &o)
		res, err := Run(context.Background(), tt.tgt, r, o)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: error %v, want %q", tt.name, err, tt.want)
		}
		if !reflect.DeepEqual(res, Result{}) {
			t.Errorf("%s: a result next to the error", tt.name)
		}
		if missing := tt.name == "passes" || tt.name == "expects a pass" || tt.name == "other oracle"; errors.Is(err, ErrDoesNotFail) != missing {
			t.Errorf("%s: %v", tt.name, err)
		}
	}
}
