package sim

import (
	"fmt"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// asker asks for some points once per millisecond, a hundred times.
type asker struct {
	points  []string
	answers map[string][]bool
}

func (a *asker) node() Factory {
	return always(&funcNode{
		start: func(ctx Context) { ctx.SetTimer(time.Millisecond, "ask") },
		timer: func(ctx Context, _ TimerID, _ string) {
			for _, p := range a.points {
				a.answers[p] = append(a.answers[p], ctx.Buggify(p))
			}
			if ctx.Now() < 100*time.Millisecond {
				ctx.SetTimer(time.Millisecond, "ask")
			}
		},
	})
}

func newAsker(points ...string) *asker {
	return &asker{points: points, answers: map[string][]bool{}}
}

func count(bs []bool) (n int) {
	for _, b := range bs {
		if b {
			n++
		}
	}
	return n
}

// runAskers runs one asker per argument on its own node.
func runAskers(t *testing.T, seed uint64, b *Buggify, askers ...*asker) (*Sim, Result, *trace.Recorder) {
	t.Helper()
	s, rec := newSim(t, Config{Seed: seed})
	if b != nil {
		if err := s.EnableBuggify(*b); err != nil {
			t.Fatal(err)
		}
	}
	for _, a := range askers {
		s.AddNode("asker", a.node())
	}
	res := s.Run()
	mustPass(t, res)
	return s, res, rec
}

func TestBuggifyIsOffByDefault(t *testing.T) {
	a := newAsker("x", "")
	s, res, _ := runAskers(t, 1, nil, a)
	if count(a.answers["x"]) != 0 || len(s.BuggifyPoints()) != 0 {
		t.Errorf("answers %v, points %v", a.answers, s.BuggifyPoints())
	}
	// Asking leaves no mark on the run, so that adding a point to a program does
	// not change what its seeds do.
	if _, without, _ := runAskers(t, 1, nil, newAsker()); without.Hash != res.Hash {
		t.Error("asking changed the hash")
	}
}

func TestBuggifyRates(t *testing.T) {
	const seeds = 400
	active, fired, asked := 0, 0, 0
	for seed := range uint64(seeds) {
		a := newAsker("a", "b")
		s, _, rec := runAskers(t, seed, &Buggify{Activate: 0.25, Fire: 0.1}, a)
		points := s.BuggifyPoints()
		if len(points) != 2 || points[0].Name != "a" || points[1].Name != "b" {
			t.Fatalf("points %+v", points)
		}
		for _, p := range points {
			got := count(a.answers[p.Name])
			traced := 0
			for _, e := range rec.Events {
				if e.Kind == trace.KindBuggify && e.Name == p.Name {
					traced++
				}
			}
			if p.Asked != 100 || p.Fired != uint64(got) || traced != got || !p.Active && got > 0 {
				t.Fatalf("seed %d: %+v, but %d answers were true and %d traced", seed, p, got, traced)
			}
			if p.Active {
				active++
				fired += got
				asked += 100
			}
		}
	}
	if rate := float64(active) / (2 * seeds); math.Abs(rate-0.25) > 0.05 {
		t.Errorf("%v of the points were active, want 0.25", rate)
	}
	if rate := float64(fired) / float64(asked); math.Abs(rate-0.1) > 0.02 {
		t.Errorf("active points fired at a rate of %v, want 0.1", rate)
	}
}

func TestBuggifyPointsAreIndependent(t *testing.T) {
	b := &Buggify{Activate: 1, Fire: 0.5}
	alone := newAsker("a")
	runAskers(t, 5, b, alone)
	// Neither another point nor another node changes the answers.
	first, second := newAsker("0", "a", "b"), newAsker("a")
	runAskers(t, 5, b, first, second)
	if !slices.Equal(alone.answers["a"], first.answers["a"]) {
		t.Error("the answers depend on who else asks")
	}
	if slices.Equal(first.answers["a"], first.answers["b"]) || slices.Equal(first.answers["a"], second.answers["a"]) {
		t.Error("two points or two nodes got the same answers")
	}
}

func TestBuggifyOnlyReproducesARun(t *testing.T) {
	names := []string{"a", "b", "c", "d", "e", "f"}
	some := false
	for seed := range uint64(30) {
		s, res, _ := runAskers(t, seed, &Buggify{Activate: 0.5, Fire: 0.2}, newAsker(names...))
		var only []string
		for _, p := range s.BuggifyPoints() {
			if p.Active {
				only = append(only, p.Name)
			}
		}
		if len(only) == 0 {
			continue
		}
		some = some || len(only) < len(names)
		_, again, _ := runAskers(t, seed, &Buggify{Fire: 0.2, Only: only}, newAsker(names...))
		if again.Hash != res.Hash {
			t.Fatalf("seed %d: listing %v gives another run", seed, only)
		}
	}
	if !some {
		t.Error("no run used a part of the points")
	}
}

func TestBuggifyCanBeSwitchedDuringARun(t *testing.T) {
	s, _ := newSim(t, Config{})
	a := newAsker("x", "y")
	s.AddNode("asker", a.node())
	enable := func(b Buggify) func() {
		return func() {
			if err := s.EnableBuggify(b); err != nil {
				t.Error(err)
			}
		}
	}
	only := []string{"x"}
	// The caller may reuse its slice, even before the first point is asked.
	s.At(20*time.Millisecond, "on", enable(Buggify{Fire: 1, Only: only}))
	s.At(40*time.Millisecond, "off", s.DisableBuggify)
	s.At(60*time.Millisecond, "other", enable(Buggify{Fire: 1, Only: []string{"y"}}))
	s.At(20*time.Millisecond, "change", func() { only[0] = "changed by the caller" })
	mustPass(t, s.Run())
	for i := range 100 {
		at := i + 1
		// The switch at a full millisecond may come before or after the timer.
		if at%20 == 0 {
			continue
		}
		wantX, wantY := at > 20 && at < 40, at > 60
		if a.answers["x"][i] != wantX || a.answers["y"][i] != wantY {
			t.Fatalf("at %dms: x %v, y %v", at, a.answers["x"][i], a.answers["y"][i])
		}
	}
}

func TestBuggifyIsDeterministic(t *testing.T) {
	setup := func(s *Sim) error {
		s.AddNode("a", newAsker("x", "y").node())
		s.AddNode("b", newAsker("y", "z").node())
		return s.EnableBuggify(Buggify{Activate: 0.7, Fire: 0.3})
	}
	seen := map[trace.Hash]bool{}
	for seed := range uint64(20) {
		res, err := CheckDeterminism(Config{Seed: seed}, setup)
		if err != nil {
			t.Fatal(err)
		}
		seen[res.Hash] = true
	}
	if len(seen) != 20 {
		t.Errorf("20 seeds gave %d executions", len(seen))
	}
}

func TestBuggifyMisuse(t *testing.T) {
	for _, b := range []Buggify{
		{Activate: -0.1}, {Activate: 1.1}, {Fire: -1}, {Fire: math.NaN()}, {Fire: 0.5, Only: []string{"a", ""}},
	} {
		s, _ := newSim(t, Config{})
		if err := s.EnableBuggify(b); err == nil {
			t.Errorf("%+v was accepted", b)
		}
	}

	s, _ := newSim(t, Config{})
	if err := s.EnableBuggify(Buggify{Activate: 1, Fire: 1}); err != nil {
		t.Fatal(err)
	}
	s.AddNode("a", newAsker("").node())
	_ = mustFail(t, s.Run(), FailMisuse)

	// A node that crashed in the middle of a callback takes no more paths.
	s, _ = newSim(t, Config{})
	if err := s.EnableBuggify(Buggify{Activate: 1, Fire: 1}); err != nil {
		t.Fatal(err)
	}
	var before, after bool
	s.AddNode("a", always(&funcNode{start: func(ctx Context) {
		before = ctx.Buggify("x")
		s.Crash(0)
		after = ctx.Buggify("x")
	}}))
	mustPass(t, s.Run())
	if p := s.BuggifyPoints(); !before || after || p[0].Asked != 1 {
		t.Errorf("before %v, after %v, points %+v", before, after, p)
	}
}

func TestFailureNamesTheCheck(t *testing.T) {
	s, _ := newSim(t, Config{})
	s.AddNode("a", idle())
	s.AfterEvent("fine", func() error { return nil })
	s.AfterEvent("broken", func() error { return fmt.Errorf("oops") })
	if f := mustFail(t, s.Run(), FailInvariant); f.Check != "broken" {
		t.Errorf("check is %q", f.Check)
	}
}
