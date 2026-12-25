package shrink

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

// Every fault that can be generated can be taken apart and put together again,
// and every part of it is still a valid fault.
func TestPlacesAndEffectsOfEveryKind(t *testing.T) {
	const nodes = 4
	kinds := slices.Concat(fault.Kinds(), fault.DamagingKinds(), fault.SpecialKinds())
	seen := map[string]int{}
	for seed := range uint64(300) {
		plan, err := fault.Generate(seed, fault.Profile{
			Nodes: []sim.NodeID{0, 1, 2, 3}, End: 10 * time.Second, Kinds: kinds, MaxDamaged: nodes,
		})
		if err != nil {
			t.Fatal(err)
		}
		valid := func(f fault.Fault) {
			t.Helper()
			if err := (fault.Plan{Faults: []fault.Fault{f}}).Validate(nodes); err != nil {
				t.Fatalf("seed %d: %v", seed, err)
			}
		}
		for i := range plan.Faults {
			fresh := func() *fault.Fault { return &plan.Clone().Faults[i] }
			f := fresh()
			seen[f.Name()]++
			at := placesOf(f, nodes)
			if len(at) == 0 {
				t.Fatalf("%v is nowhere", f)
			}
			everywhere := f.Net != nil && f.Net.Everywhere
			if everywhere && len(at) != nodes*(nodes-1) {
				t.Fatalf("%v: %d links", f, len(at))
			}
			setPlaces(f, at)
			if !everywhere && !reflect.DeepEqual(f, fresh()) {
				t.Fatalf("%v became %v", fresh(), f)
			}
			if f.Flip == nil {
				for j := range at {
					f := fresh()
					setPlaces(f, at[j:j+1])
					valid(*f)
					if got := placesOf(f, nodes); !slices.Equal(got, at[j:j+1]) {
						t.Fatalf("%v hits %v, want %v", f, got, at[j])
					}
				}
			}

			process := len(f.Crash)+len(f.Kill)+len(f.Stop)+len(f.Pause) > 0
			all := effectsOf(fresh())
			if (len(all) == 0) != (process || f.Flip != nil) {
				t.Fatalf("%v has %d effects", f, len(all))
			}
			for k := range all {
				f := fresh()
				e := effectsOf(f)[k]
				if e.count != 1 || (e.strength > 0) != (e.weaken != nil) || e.strength < 0 {
					t.Fatalf("%v: effect %+v", f, e)
				}
				if e.weaken != nil {
					e.weaken(1)
					valid(*f)
					if now := effectsOf(f); len(now) != len(all) || now[k].strength != 1 {
						t.Fatalf("%v weakened to %v", fresh(), f)
					}
				}
				e.clear()
				if len(effectsOf(f)) != len(all)-1 {
					t.Fatalf("%v without effect %d is %v", fresh(), k, f)
				}
			}
		}
	}
	for _, k := range kinds {
		if k != fault.RarePaths && seen[string(k)] == 0 {
			t.Errorf("no fault of kind %q", k)
		}
	}
}

func TestEverywhereBecomesAList(t *testing.T) {
	two := []place{{node: 0}, {node: 2}}
	for _, f := range []fault.Fault{
		{Clock: &clock.Fault{Everywhere: true, Jump: -time.Second}},
		{Disk: &disk.Fault{Everywhere: true, Full: true}},
	} {
		if got := placesOf(&f, 3); !slices.Equal(got, []place{{node: 0}, {node: 1}, {node: 2}}) {
			t.Errorf("%v hits %v", f, got)
		}
		setPlaces(&f, two)
		if err := (fault.Plan{Faults: []fault.Fault{f}}).Validate(3); err != nil || !slices.Equal(placesOf(&f, 3), two) {
			t.Errorf("%v: %v", f, err)
		}
	}
}

func TestWeakenKeepsTheDirection(t *testing.T) {
	f := fault.Fault{Clock: &clock.Fault{Nodes: []sim.NodeID{0}, Jump: -time.Second, Drift: -7}}
	e := effectsOf(&f)
	if e[0].strength != time.Second || e[1].strength != 7 {
		t.Errorf("strengths %v and %v", e[0].strength, e[1].strength)
	}
	e[0].weaken(time.Millisecond)
	e[1].weaken(3)
	if f.Clock.Jump != -time.Millisecond || f.Clock.Drift != -3 {
		t.Errorf("weakened to %v", f)
	}
}

func TestMeasure(t *testing.T) {
	const s = time.Second
	rep := target.Report{Nodes: []string{"a", "b", "c"}, Ops: 7, Spec: target.Spec{
		Load: target.Load{From: s, Ops: 10, Skip: []int{2, 5, 9}}, // number 9 never came up
		Plan: &fault.Plan{Heal: 20 * s, Buggify: &sim.Buggify{Only: []string{"x", "y"}}, Faults: []fault.Fault{
			{At: 2 * s, For: 3 * s, Crash: []sim.NodeID{0, 1}},
			{At: 19 * s, Net: &net.Fault{Everywhere: true, Delay: s, Jitter: 2 * s, Loss: 0.5}},              // 1 s left
			{At: 18 * s, For: 9 * s, Clock: &clock.Fault{Nodes: []sim.NodeID{2}, Jump: -4 * s, Drift: -500}}, // 2 s left
			{At: s, Flip: &fault.Flip{Bits: 1}},
		}},
	}}
	want := Size{
		Faults: 4, RarePaths: 2, Ops: 5, Places: 2 + 6 + 1 + 1, Effects: 3 + 2,
		Strength: 7*s + 500, Time: s + 20*s + (2+3)*s + (19+1)*s + (18+2)*s + s,
	}
	if got := Measure(&rep); got != want {
		t.Errorf("size %+v\nwant %+v", got, want)
	}
	rep.Spec.Plan.Buggify.Only = nil
	if got := Measure(&rep).RarePaths; got != Unlisted {
		t.Errorf("%d rare paths", got)
	}
	never := target.Report{Spec: target.Spec{Plan: &fault.Plan{Faults: []fault.Fault{{At: s, Kill: []sim.NodeID{0}}}}}}
	if got := Measure(&never).Time; got != time.Hour+s {
		t.Errorf("a fault that never ends counts %v", got)
	}
}

func TestSizeOrder(t *testing.T) {
	// Each is smaller than the next because of the first field that differs.
	sizes := []Size{
		{}, {Time: 1}, {Strength: 1}, {Effects: 1, Time: 9}, {Places: 1}, {Ops: 1, Places: 1}, {Ops: 2},
		{RarePaths: 1}, {RarePaths: Unlisted, Ops: 9}, {Faults: 1}, {Faults: 1, Time: 1}, {Faults: 2},
	}
	for i, a := range sizes {
		for j, b := range sizes {
			if got := a.Compare(b); got < 0 != (i < j) || got > 0 != (i > j) {
				t.Errorf("%+v against %+v: %d", a, b, got)
			}
		}
	}
	for want, s := range map[string]Size{
		"no faults":                           {},
		"no faults, 1 rare path, 1 operation": {RarePaths: 1, Ops: 1},
		"1 fault in 1 place":                  {Faults: 1, Places: 1},
		"2 faults in 3 places, random rare paths, 4 operations": {Faults: 2, Places: 3, RarePaths: Unlisted, Ops: 4},
	} {
		if got := s.String(); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
