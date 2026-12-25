package fault

import (
	"math"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
)

func generate(t testing.TB, seed uint64, p Profile) Plan {
	t.Helper()
	plan, err := Generate(seed, p)
	if err != nil {
		t.Fatal(err)
	}
	return plan
}

func all() []Kind { return slices.Concat(Kinds(), DamagingKinds(), SpecialKinds()) }

func fiveNodes() Profile {
	return Profile{Nodes: ids(0, 1, 2, 3, 4), Start: time.Second, End: 11 * time.Second, Kinds: all()}
}

func without(kinds []Kind, k Kind) []Kind {
	return slices.DeleteFunc(slices.Clone(kinds), func(x Kind) bool { return x == k })
}

// used returns the kinds that a plan contains.
func used(p Plan) map[Kind]int {
	m := map[Kind]int{}
	for i := range p.Faults {
		m[Kind(p.Faults[i].Name())]++
	}
	if p.Buggify != nil {
		m[RarePaths]++
	}
	return m
}

func TestGeneratedPlansAreValid(t *testing.T) {
	profiles := map[string]Profile{
		"five nodes":  fiveNodes(),
		"clients":     {Nodes: ids(2, 0, 1), Clients: ids(4, 3), End: time.Second, Kinds: all()},
		"two nodes":   {Nodes: ids(4, 1), End: time.Minute, Kinds: Kinds(), Steady: true},
		"one node":    {Nodes: ids(3), End: time.Minute, Kinds: all(), MaxDamaged: 1, Steady: true},
		"one server":  {Nodes: ids(3), Clients: ids(1), End: time.Hour, MaxDown: 1, MaxFaults: 50},
		"no time":     {Nodes: ids(0, 1, 2), End: 1, Kinds: all(), Steady: true},
		"endless":     {Nodes: ids(0, 1, 2), End: math.MaxInt64, Kinds: all(), Steady: true},
		"many faults": {Nodes: ids(0, 1, 2), End: time.Second, MaxFaults: 1000, MaxDown: 1},
	}
	for name, profile := range profiles {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for seed := range uint64(200) {
				plan := generate(t, seed, profile)
				if err := plan.Validate(5); err != nil {
					t.Fatalf("seed %d: %v", seed, err)
				}
				if plan.Heal != profile.End {
					t.Fatalf("heals at %v", plan.Heal)
				}
				for i, f := range plan.Faults {
					if f.At < profile.Start || i > 0 && f.At < plan.Faults[i-1].At {
						t.Fatalf("seed %d: entry %d is out of order or too early: %v", seed, i, f)
					}
					if f.For > 0 && f.At+f.For >= plan.Heal {
						t.Fatalf("seed %d: %v outlasts the plan", seed, f)
					}
					if !slices.IsSorted(f.processes()) {
						t.Fatalf("seed %d: unsorted nodes in %v", seed, f)
					}
				}
			}
		})
	}
}

func TestEveryKindComesUp(t *testing.T) {
	const seeds = 300
	runs := map[Kind]int{}
	total := map[Kind]int{}
	for seed := range uint64(seeds) {
		for k, n := range used(generate(t, seed, fiveNodes())) {
			runs[k]++
			total[k] += n
		}
	}
	for _, k := range all() {
		// Half of the plans use a kind, and a few of those draw no fault.
		if runs[k] < seeds/4 || runs[k] > seeds*6/10 {
			t.Errorf("%s comes up in %d of %d plans", k, runs[k], seeds)
		}
		// On average 3.5 faults in half of the plans, and more if one of them makes others follow.
		most := seeds * 5 / 2
		if k == Shutdown {
			most = seeds * 5
		}
		if k != RarePaths && (total[k] < seeds || total[k] > most) {
			t.Errorf("%s: %d faults in %d plans", k, total[k], seeds)
		}
	}
	if len(runs) != len(all()) {
		t.Errorf("unknown kinds: %v", runs)
	}
	steady := fiveNodes()
	steady.Steady, steady.MaxFaults = true, 100
	for seed := range uint64(20) {
		if got := used(generate(t, seed, steady)); len(got) < len(all())-3 {
			t.Errorf("seed %d: a steady plan uses only %v", seed, got)
		}
	}
}

// Every effect that a kind can have must come up.
func TestEffectsVary(t *testing.T) {
	seen := map[string]int{}
	note := func(on bool, name string) {
		if on {
			seen[name]++
		}
	}
	for seed := range uint64(100) {
		for _, f := range generate(t, seed, fiveNodes()).Faults {
			if n := f.Net; n != nil {
				note(n.Delay > 0 && n.Jitter > 0, "delay")
				note(n.Loss > 0, "loss")
				note(n.Duplicate > 0, "duplicate")
				note(n.Reorder > 0 && n.ReorderDelay > 0, "reorder")
				note(n.Bandwidth > 0, "bandwidth")
				note(n.Block && n.SpareInFlight, "spare in flight")
				note(n.Block && !n.SpareInFlight, "cut in flight")
				note(n.Everywhere, "everywhere")
				note(len(n.Links) == 1, "single link")
			}
			if c := f.Clock; c != nil {
				note(c.Jump > 0, "jump forward")
				note(c.Jump < 0, "jump back")
				note(c.Drift > 0, "fast")
				note(c.Drift < 0, "slow")
			}
			if d := f.Disk; d != nil {
				note(d.Delay > 0, "slow disk")
				note(d.Full, "full")
				note(d.ReadError > 0 && d.WriteError == 0, "read errors")
				note(d.ReadError == 0 && d.WriteError > 0, "write errors")
				note(d.ReadError > 0 && d.WriteError > 0, "both errors")
				note(d.SyncError > 0, "sync errors")
				note(d.IgnoreSync > 0, "ignored syncs")
				note(d.Corrupt > 0, "corruption")
			}
			if n := len(f.processes()); n > 0 {
				note(n == 1, "one node")
				note(n > 1 && n < 5, "some nodes")
				note(n == 5, "all nodes")
			}
		}
	}
	const effects = 24
	if len(seen) != effects {
		t.Errorf("%d effects, want %d: %v", len(seen), effects, seen)
	}
	for name, n := range seen {
		if n < 10 {
			t.Errorf("%s comes up only %d times", name, n)
		}
	}
}

func TestSwarmsDiffer(t *testing.T) {
	seen := map[string]bool{}
	for seed := range uint64(200) {
		plan := generate(t, seed, fiveNodes())
		if s := plan.String(); seen[s] {
			t.Errorf("seed %d repeats a plan", seed)
		} else {
			seen[s] = true
		}
		if again := generate(t, seed, fiveNodes()); !reflect.DeepEqual(plan, again) {
			t.Fatalf("seed %d gives two plans", seed)
		}
	}
}

// Taking a kind out of the profile must not disturb the others.
func TestKindsAreIndependent(t *testing.T) {
	for seed := range uint64(40) {
		full := generate(t, seed, fiveNodes())
		for _, k := range all() {
			p := fiveNodes()
			p.Kinds = without(p.Kinds, k)
			got := generate(t, seed, p)
			want := full.Clone()
			want.Faults = slices.DeleteFunc(want.Faults, func(f Fault) bool { return Kind(f.Name()) == k })
			if k == RarePaths {
				want.Buggify = nil
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("seed %d without %s:\n%v\nwant\n%v", seed, k, got, want)
			}
		}
		// Neither does the order in which they are listed.
		p := fiveNodes()
		slices.Reverse(p.Kinds)
		if !reflect.DeepEqual(generate(t, seed, p), full) {
			t.Fatalf("seed %d: the order of the kinds matters", seed)
		}
	}
}

func TestMaxDown(t *testing.T) {
	reached := map[int]int{}
	hit := make([]int, 5)
	for limit := range 4 {
		for seed := range uint64(200) {
			p := fiveNodes()
			p.MaxDown, p.Steady, p.MaxFaults = limit, true, 20
			plan := generate(t, seed, p)
			worst := 0
			for _, f := range plan.Faults {
				if len(f.processes()) == 0 {
					continue
				}
				// Count at the beginning of each fault, which is when it peaks.
				down := map[sim.NodeID]bool{}
				for _, g := range plan.Faults {
					if g.At <= f.At && (g.For == 0 || g.At+g.For >= f.At) {
						for _, id := range g.processes() {
							down[id] = true
						}
					}
				}
				worst = max(worst, len(down))
				if limit == 1 {
					for _, id := range f.processes() {
						hit[id]++
					}
				}
			}
			if limit > 0 && worst > limit {
				t.Fatalf("seed %d: %d nodes down, the limit is %d", seed, worst, limit)
			}
			if limit > 0 && worst == limit || limit == 0 && worst == 5 {
				reached[limit]++
			}
		}
		if reached[limit] < 150 {
			t.Errorf("with a limit of %d the worst case comes up in only %d of 200 plans", limit, reached[limit])
		}
	}
	if slices.Min(hit)*5 < slices.Max(hit)*4 {
		t.Errorf("the limit favours some nodes: %v", hit)
	}
}

// The limit only touches crashes, kills, shutdowns and pauses.
func TestMaxDownLeavesOtherKindsAlone(t *testing.T) {
	others := func(p Plan) []Fault {
		return slices.DeleteFunc(p.Clone().Faults, func(f Fault) bool { return len(f.processes()) > 0 })
	}
	for seed := range uint64(50) {
		p := fiveNodes()
		free := generate(t, seed, p)
		p.MaxDown = 1
		if limited := generate(t, seed, p); !reflect.DeepEqual(others(free), others(limited)) {
			t.Fatalf("seed %d: the limit changed other faults", seed)
		}
	}
}

// With Aftershocks the plan has all that it has without, and more crashes.
func TestAftershocks(t *testing.T) {
	count := func(p Plan) (n int) {
		for _, f := range p.Faults {
			if len(f.Crash)+len(f.Kill) > 0 {
				n++
			}
		}
		return n
	}
	for _, second := range []Kind{Crash, Kill} {
		stops, always, half := 0, 0, 0
		for seed := range uint64(200) {
			p := fiveNodes()
			if second == Kill {
				p.Kinds = without(p.Kinds, Crash)
			}
			plain := generate(t, seed, p)
			p.Aftershocks = 0.5
			half += count(generate(t, seed, p)) - count(plain)
			p.Aftershocks = 1
			plan := generate(t, seed, p)
			if err := plan.Validate(5); err != nil {
				t.Fatal(err)
			}
			always += count(plan) - count(plain)

			extra := plan.Clone().Faults
			for _, f := range plain.Faults {
				i := slices.IndexFunc(extra, func(g Fault) bool { return reflect.DeepEqual(f, g) })
				if i < 0 {
					t.Fatalf("seed %d: %v is missing", seed, f)
				}
				extra = slices.Delete(extra, i, i+1)
				if len(f.Crash)+len(f.Kill) > 0 && f.For > 0 {
					stops++
				}
			}
			for _, f := range extra {
				if (second == Crash) != (len(f.Crash) > 0) || f.At >= p.End || f.At+f.For >= p.End {
					t.Fatalf("seed %d: aftershock %v", seed, f)
				}
				if !slices.ContainsFunc(plain.Faults, func(g Fault) bool {
					return slices.Equal(slices.Concat(g.Crash, g.Kill), slices.Concat(f.Crash, f.Kill)) && g.For > 0 && g.At+g.For <= f.At
				}) {
					t.Fatalf("seed %d: %v follows nothing", seed, f)
				}
			}
		}
		// A few would come after the end.
		if always > stops || always < stops*9/10 || half < always*2/5 || half > always*3/5 {
			t.Errorf("%s: %d stops, %d aftershocks, %d with a probability of a half", second, stops, always, half)
		}
	}
}

// Some shutdowns go through the whole cluster, one node after the other, and all of them give the nodes time to finish.
func TestRollingRestarts(t *testing.T) {
	p := fiveNodes()
	p.Kinds, p.MaxFaults, p.Steady = []Kind{Shutdown}, 1, true
	complete := map[string]bool{}
	for seed := range uint64(500) {
		plan := generate(t, seed, p)
		for i, f := range plan.Faults {
			if f.For != 0 && f.For < 500*ms {
				t.Fatalf("seed %d: %v is too short", seed, f)
			}
			if i+5 > len(plan.Faults) {
				continue
			}
			order := ""
			for j, next := range plan.Faults[i : i+5] {
				if len(next.Stop) != 1 || strings.Contains(order, next.Stop[0].String()) || j > 0 && next.For != 0 && next.For != f.For {
					break
				}
				if j > 0 {
					if last := plan.Faults[i+j-1]; next.At <= last.At+last.For {
						break
					}
				}
				order += next.Stop[0].String()
			}
			if len(order) == len("n0n1n2n3n4") {
				complete[order] = true
			}
		}
	}
	if len(complete) < 20 {
		t.Errorf("only %d orders in which all nodes were restarted: %v", len(complete), complete)
	}
}

func TestLimitDown(t *testing.T) {
	for _, tt := range []struct {
		name   string
		faults []Fault
		want   string
	}{
		{"overlap", []Fault{{At: 1, For: 5, Crash: ids(0)}, {At: 2, For: 1, Kill: ids(1)}}, "1ns for 5ns: crash (n0)"},
		{"same node twice", []Fault{{At: 1, For: 5, Crash: ids(0)}, {At: 2, For: 9, Pause: ids(0)}, {At: 8, For: 1, Kill: ids(1)}},
			"1ns for 5ns: crash (n0); 2ns for 9ns: pause (n0)"},
		{"one after the other", []Fault{{At: 1, For: 2, Crash: ids(0)}, {At: 4, For: 1, Kill: ids(1)}},
			"1ns for 2ns: crash (n0); 4ns for 1ns: kill (n1)"},
		{"back to back", []Fault{{At: 1, For: 2, Crash: ids(0)}, {At: 3, For: 1, Kill: ids(1)}}, "1ns for 2ns: crash (n0)"},
		{"too many at once", []Fault{{At: 1, For: 2, Crash: ids(3, 1, 2)}}, "1ns for 2ns: crash (n3)"},
		{"to the end", []Fault{{At: 1, Crash: ids(0)}, {At: 100, For: 1, Pause: ids(1)}}, "1ns to the end: crash (n0)"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var got []string
			for _, f := range limitDown(tt.faults, 1) {
				got = append(got, f.String())
			}
			if s := strings.Join(got, "; "); s != tt.want {
				t.Errorf("got  %s\nwant %s", s, tt.want)
			}
		})
	}
}

// Silent damage must stay on the same few nodes for the whole run.
func TestDamageStaysOnAMinority(t *testing.T) {
	victims := map[sim.NodeID]int{}
	for _, tt := range []struct{ max, want int }{{0, 2}, {1, 1}, {3, 3}, {9, 5}} {
		full := 0
		for seed := range uint64(100) {
			p := fiveNodes()
			p.Kinds, p.MaxDamaged, p.MaxFaults = DamagingKinds(), tt.max, 20
			damaged := map[sim.NodeID]bool{}
			for _, f := range generate(t, seed, p).Faults {
				if f.Flip != nil {
					damaged[f.Flip.Node] = true
				} else {
					for _, id := range f.Disk.Nodes {
						damaged[id] = true
					}
				}
			}
			if len(damaged) > tt.want {
				t.Fatalf("MaxDamaged %d, seed %d: %d nodes damaged", tt.max, seed, len(damaged))
			}
			if len(damaged) == tt.want {
				full++
			}
			for id := range damaged {
				victims[id]++
			}
		}
		if full < 50 {
			t.Errorf("MaxDamaged %d: only %d of 100 plans damage %d nodes", tt.max, full, tt.want)
		}
	}
	if len(victims) != 5 {
		t.Errorf("only some nodes are ever damaged: %v", victims)
	}
}

func TestClientsAreSpared(t *testing.T) {
	p := Profile{Nodes: ids(0, 1, 2), Clients: ids(3, 4), End: 10 * time.Second, Kinds: all()}
	client := func(id sim.NodeID) bool { return id >= 3 }
	type view struct{ a, b bool } // a client can reach each side
	views := map[view]int{}
	for seed := range uint64(300) {
		for _, f := range generate(t, seed, p).Faults {
			nodes := slices.Clone(f.processes())
			if f.Clock != nil {
				nodes = append(nodes, f.Clock.Nodes...)
			}
			if f.Disk != nil {
				nodes = append(nodes, f.Disk.Nodes...)
			}
			if f.Flip != nil {
				nodes = append(nodes, f.Flip.Node)
			}
			if slices.ContainsFunc(nodes, client) {
				t.Fatalf("seed %d: %v hits a client", seed, f)
			}
			if f.Net == nil || Kind(f.Name()) != Partition {
				continue
			}
			cut := 0
			for _, s := range p.Nodes {
				if slices.Contains(f.Net.Links, net.Link{From: 3, To: s}) {
					cut++
				}
			}
			views[view{cut < 3, cut == 0}]++
		}
	}
	// A client cut off from some servers, and one that sees them all.
	if views[view{true, false}] < 50 || views[view{true, true}] < 50 {
		t.Errorf("clients see too little variety: %v", views)
	}
}

func TestPartitionShapesComeUp(t *testing.T) {
	p := fiveNodes()
	p.Kinds, p.MaxFaults = []Kind{Partition, OneWay}, 20
	shapes := map[int]int{} // by number of links cut
	oneWay := 0
	for seed := range uint64(100) {
		for _, f := range generate(t, seed, p).Faults {
			shapes[len(f.Net.Links)]++
			symmetric := true
			for _, l := range f.Net.Links {
				symmetric = symmetric && slices.Contains(f.Net.Links, net.Link{From: l.To, To: l.From})
			}
			if symmetric != (Kind(f.Name()) == Partition) {
				t.Fatalf("%v: symmetric %v", f, symmetric)
			}
			if !symmetric {
				oneWay++
			}
		}
	}
	// Split 1+4: 8, split 2+3: 12, bridge 2+1+2: 8 and 1+1+3: 6, ring: 10.
	for _, n := range []int{6, 8, 10, 12} {
		if shapes[n] < 20 {
			t.Errorf("%d partitions cut %d links", shapes[n], n)
		}
	}
	if oneWay < 100 {
		t.Errorf("%d one-way partitions", oneWay)
	}
}

func TestKindsWithoutUseAreSkipped(t *testing.T) {
	p := Profile{Nodes: ids(0), End: time.Minute, Steady: true, MaxFaults: 100}
	for seed := range uint64(20) {
		for _, f := range generate(t, seed, p).Faults {
			if f.Net != nil {
				t.Fatalf("a network fault for a single node: %v", f)
			}
		}
	}
	// With a client there is a network.
	p.Clients = ids(1)
	if got := used(generate(t, 1, p)); got[Partition] == 0 || got[OneWay] == 0 || got[Loss] == 0 {
		t.Errorf("no network faults between a server and its client: %v", got)
	}
}

func TestProfileErrors(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(p *Profile)
		want   string
	}{
		{"no nodes", func(p *Profile) { p.Nodes = nil }, "Nodes is empty"},
		{"negative node", func(p *Profile) { p.Nodes = ids(-1) }, "negative node"},
		{"node twice", func(p *Profile) { p.Nodes = ids(1, 1) }, "n1 is listed twice"},
		{"client is a node", func(p *Profile) { p.Clients = ids(1) }, "n1 is listed twice"},
		{"no end", func(p *Profile) { p.End = 0 }, "Start < End"},
		{"no window", func(p *Profile) { p.End = p.Start }, "Start < End"},
		{"negative start", func(p *Profile) { p.Start = -1 }, "Start < End"},
		{"unknown kind", func(p *Profile) { p.Kinds = []Kind{"gremlins"} }, `unknown kind "gremlins"`},
		{"kind twice", func(p *Profile) { p.Kinds = []Kind{Crash, Kill, Crash} }, `"crash" is listed twice`},
		{"negative faults", func(p *Profile) { p.MaxFaults = -1 }, "MaxFaults"},
		{"too many faults", func(p *Profile) { p.MaxFaults = 1001 }, "MaxFaults"},
		{"negative limit", func(p *Profile) { p.MaxDown = -1 }, "MaxDown is negative"},
		{"negative damage", func(p *Profile) { p.MaxDamaged = -1 }, "MaxDamaged is negative"},
		{"negative probability", func(p *Profile) { p.Aftershocks = -0.1 }, "Aftershocks is -0.1"},
		{"more than certain", func(p *Profile) { p.Aftershocks = 1.1 }, "Aftershocks is 1.1"},
		{"no probability", func(p *Profile) { p.Aftershocks = math.NaN() }, "Aftershocks is NaN"},
		{"damage to a single node", func(p *Profile) { p.Nodes = ids(0) }, "set MaxDamaged"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			p := fiveNodes()
			tt.change(&p)
			if _, err := Generate(1, p); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want %q", err, tt.want)
			}
		})
	}
}

func TestMinority(t *testing.T) {
	for n, want := range map[int]int{0: 0, 1: 0, 2: 0, 3: 1, 4: 1, 5: 2, 7: 3} {
		if got := Minority(n); got != want {
			t.Errorf("Minority(%d) = %d, want %d", n, got, want)
		}
	}
}

func TestSupportedAndUnleash(t *testing.T) {
	bare, err := sim.New(sim.Config{Seed: 4})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := Supported(bare), []Kind{Crash, Kill, Pause, RarePaths}; !slices.Equal(got, want) {
		t.Errorf("a bare run supports %v, want %v", got, want)
	}
	full, err := sim.New(world(t, 4))
	if err != nil {
		t.Fatal(err)
	}
	if got := Supported(full); !slices.Equal(got, Kinds()) {
		t.Errorf("a full run supports %v", got)
	}
	if _, err := Unleash(bare, Profile{End: time.Second}); err == nil {
		t.Error("unleashed faults on a run without nodes")
	}
	addBusy(bare, 4)
	plan, err := Unleash(bare, Profile{Clients: ids(2), End: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	want := generate(t, 4, Profile{Nodes: ids(0, 1, 3), Clients: ids(2), End: time.Second, Kinds: Supported(bare)})
	if !reflect.DeepEqual(plan, want) {
		t.Errorf("got %v\nwant %v", plan, want)
	}
	if bare.Pending() < 4+len(plan.Faults)+1 {
		t.Error("the plan was not applied")
	}
	if _, err := Unleash(bare, Profile{End: time.Second, Kinds: []Kind{FullDisk}, Steady: true, MaxFaults: 100}); err == nil {
		t.Error("unleashed disk faults on a run without disks")
	}
}

// Seeds must give the same plan on every platform and in later versions, or
// recorded seeds become worthless.
func TestGoldenPlan(t *testing.T) {
	p := fiveNodes()
	p.MaxFaults, p.MaxDown = 2, 1
	const want = `1.266022121s for 533.760519ms: reordering (reorder 0.16, reorder delay 16.861323ms: n0>n3 n1>n3 n2>n3 n3>n0 n3>n1 n3>n2 n3>n4 n4>n3)
1.301735586s for 1.743835434s: kill (n0)
3.241530363s for 120.293464ms: slow disk (delay 93.465618ms: n4)
3.744399794s for 296.990203ms: pause (n0)
3.872102219s for 57.600015ms: clock jump (jump +7.593342387s: n0 n1 n2 n3 n4)
5.574454664s to the end: reordering (reorder 0.53, reorder delay 43.574001ms: all links)
5.973290004s for 3.280518667s: reordering (reorder 0.86, reorder delay 42.454402ms: n0>n1 n1>n0 n1>n2 n1>n3 n1>n4 n2>n1 n3>n1 n4>n1)
6.596934978s for 430.183178ms: clock jump (jump +867.913259ms: n0)
7.669362725s for 98.924736ms: duplication (duplicate 0.42: all links)
7.803664235s for 302.298874ms: duplication (duplicate 0.22: n0>n1 n0>n2 n0>n3 n0>n4 n1>n0 n2>n0 n3>n0 n4>n0)
8.748895287s for 110.481722ms: clock jump (jump +35m25.447503386s: n1)
8.813189418s for 518.838971ms: shutdown (n2)
buggify: activate 0.25, fire 0.05
11s: heal`
	if got := generate(t, 7, p).String(); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}

func FuzzGenerate(f *testing.F) {
	f.Add(uint64(1), int64(0), int64(time.Second), uint8(3), uint8(1), 5, 1)
	f.Fuzz(func(t *testing.T, seed uint64, start, end int64, nodes, clients uint8, faults, down int) {
		p := Profile{Start: time.Duration(start), End: time.Duration(end), MaxFaults: faults, MaxDown: down}
		for i := range int(nodes%8) + int(clients%4) {
			if i < int(nodes%8) {
				p.Nodes = append(p.Nodes, sim.NodeID(i))
			} else {
				p.Clients = append(p.Clients, sim.NodeID(i))
			}
		}
		plan, err := Generate(seed, p)
		if err != nil {
			return
		}
		if err := plan.Validate(12); err != nil {
			t.Fatal(err)
		}
	})
}
