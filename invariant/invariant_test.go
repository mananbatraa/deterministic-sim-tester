package invariant

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

const sec = time.Second

func newRun(t *testing.T, cfg sim.Config) (*sim.Sim, *Checks) {
	t.Helper()
	s, err := sim.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s, New(s)
}

// script makes a condition true and false at the given times, in turn.
type script struct {
	s     *sim.Sim
	flips []time.Duration
	asked int
	first time.Duration
}

var errUnmet = errors.New("still waiting")

func (c *script) cond() error {
	if c.asked == 0 {
		c.first = c.s.Now()
	}
	c.asked++
	met := false
	for _, at := range c.flips {
		if at <= c.s.Now() {
			met = !met
		}
	}
	if !met {
		return errUnmet
	}
	return nil
}

// run sets up a run in which something happens at every flip and at 20s.
func (c *script) run(t *testing.T) (*sim.Sim, *Checks) {
	s, checks := newRun(t, sim.Config{})
	c.s = s
	for _, at := range append(slices.Clone(c.flips), 20*sec) {
		s.At(at, "flip", func() {})
	}
	return s, checks
}

func TestLiveness(t *testing.T) {
	for _, tt := range []struct {
		name    string
		flips   []time.Duration
		settles bool
		failAt  time.Duration // 0 if the run passes
		broken  bool
	}{
		{name: "eventually in time", flips: []time.Duration{7 * sec}},
		{name: "eventually at the last moment", flips: []time.Duration{10 * sec}},
		{name: "eventually true from the start", flips: []time.Duration{0}},
		{name: "eventually for a moment", flips: []time.Duration{6 * sec, 7 * sec}},
		{name: "eventually too late", flips: []time.Duration{10*sec + 1}, failAt: 10 * sec},
		{name: "eventually too early", flips: []time.Duration{2 * sec, 3 * sec}, failAt: 10 * sec},
		{name: "eventually never", failAt: 10 * sec},
		{name: "settles in time", flips: []time.Duration{9 * sec}, settles: true},
		{name: "settles at the last moment", flips: []time.Duration{10 * sec}, settles: true},
		{name: "settles after ups and downs", flips: []time.Duration{1 * sec, 6 * sec, 8 * sec}, settles: true},
		{name: "settles too late", flips: []time.Duration{11 * sec}, settles: true, failAt: 10 * sec},
		{name: "settles for a moment", flips: []time.Duration{6 * sec, 7 * sec}, settles: true, failAt: 10 * sec},
		{name: "settles and breaks", flips: []time.Duration{6 * sec, 12 * sec}, settles: true, failAt: 12 * sec, broken: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &script{flips: tt.flips}
			s, checks := c.run(t)
			add := checks.Eventually
			if tt.settles {
				add = checks.Settles
			}
			add("goal", 5*sec, 5*sec, c.cond)
			if got := checks.Pending(); !slices.Equal(got, []string{"goal"}) {
				t.Errorf("pending at the start: %v", got)
			}
			res := s.Run()
			if c.first < 5*sec {
				t.Errorf("asked at %v already", c.first)
			}
			if tt.failAt == 0 {
				if res.Failure != nil || len(checks.Pending()) != 0 {
					t.Errorf("failure %v, pending %v", res.Failure, checks.Pending())
				}
				return
			}
			var le *LivenessError
			f := res.Failure
			if f == nil || f.Kind != sim.FailInvariant || f.Check != "goal" || f.At != tt.failAt || !errors.As(f, &le) {
				t.Fatalf("failure %+v, want one at %v", f, tt.failAt)
			}
			if le.Broken != tt.broken || le.From != 5*sec || le.Deadline != 10*sec || !errors.Is(f, errUnmet) {
				t.Errorf("error %+v", le)
			}
			if !strings.Contains(f.Msg, "still waiting") || strings.Contains(f.Msg, "any more") != tt.broken {
				t.Errorf("message %q", f.Msg)
			}
		})
	}
}

func TestEventuallyStopsAsking(t *testing.T) {
	c := &script{flips: []time.Duration{6 * sec, 7 * sec, 8 * sec}}
	s, checks := c.run(t)
	checks.Eventually("goal", 5*sec, 5*sec, c.cond)
	s.Run()
	if c.asked != 1 {
		t.Errorf("asked %d times, want once at 6s", c.asked)
	}
}

func TestQuietRunsStillMeetTheirDeadline(t *testing.T) {
	s, checks := newRun(t, sim.Config{})
	checks.Eventually("goal", sec, -5, func() error { return ErrNotYet })
	res := s.Run()
	if res.Failure == nil || res.Failure.At != sec || !errors.Is(res.Failure, ErrNotYet) {
		t.Errorf("failure %v", res.Failure)
	}
}

func TestPendingAfterAShortRun(t *testing.T) {
	s, checks := newRun(t, sim.Config{MaxTime: 3 * sec})
	checks.Eventually("early", sec, sec, func() error { return nil })
	checks.Eventually("late", sec, 5*sec, func() error { return ErrNotYet })
	checks.Settles("stable", sec, 5*sec, func() error { return nil })
	if res := s.Run(); res.Failure != nil || res.Reason != sim.StopMaxTime {
		t.Fatalf("result %+v", res)
	}
	if got := checks.Pending(); !slices.Equal(got, []string{"late", "stable"}) {
		t.Errorf("pending %v", got)
	}
}

func TestAlwaysFailsAtTheCulprit(t *testing.T) {
	s, checks := newRun(t, sim.Config{})
	x := 0
	for i := range 10 {
		s.At(time.Duration(i)*sec, "step", func() { x++ })
	}
	checks.Always("small", func() error {
		if x > 4 {
			return fmt.Errorf("x is %d", x)
		}
		return nil
	})
	f := s.Run().Failure
	if f == nil || f.At != 4*sec || f.Check != "small" || f.Msg != "small: x is 5" {
		t.Errorf("failure %+v", f)
	}
}

func TestNilConditionsAreMisuse(t *testing.T) {
	for name, add := range map[string]func(c *Checks){
		"always":     func(c *Checks) { c.Always("x", nil) },
		"eventually": func(c *Checks) { c.Eventually("x", 0, sec, nil) },
		"settles":    func(c *Checks) { c.Settles("x", 0, sec, nil) },
	} {
		s, checks := newRun(t, sim.Config{})
		add(checks)
		if f := s.Run().Failure; f == nil || f.Kind != sim.FailMisuse {
			t.Errorf("%s: failure %v", name, f)
		}
	}
}

func TestChecksAreDeterministic(t *testing.T) {
	setup := func(s *sim.Sim) error {
		c := New(s)
		c.Eventually("a", sec, sec, func() error { return nil })
		c.Settles("b", sec, sec, func() error { return nil })
		return nil
	}
	if _, err := sim.CheckDeterminism(sim.Config{}, setup); err != nil {
		t.Error(err)
	}
}

func TestFixed(t *testing.T) {
	var leaders Fixed[int, string]
	if _, ok := leaders.Get(1); ok || leaders.Len() != 0 {
		t.Error("the zero value knows something")
	}
	for _, tt := range []struct {
		term int
		node string
		want string
	}{
		{1, "a", ""}, {1, "a", ""}, {2, "b", ""}, {1, "b", "1 was a and is now b"}, {1, "a", ""}, {0, "", ""}, {0, "c", "0 was  and is now c"},
	} {
		err := leaders.Observe(tt.term, tt.node)
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || err.Error() != tt.want) {
			t.Errorf("%d %s: err = %v, want %q", tt.term, tt.node, err, tt.want)
		}
	}
	if v, ok := leaders.Get(1); !ok || v != "a" || leaders.Len() != 3 {
		t.Errorf("term 1 has %q, %d terms", v, leaders.Len())
	}
}

func TestMonotonic(t *testing.T) {
	var commit Monotonic[sim.NodeID, int]
	for _, tt := range []struct {
		node  sim.NodeID
		value int
		want  string
	}{
		{0, -5, ""}, {0, 3, ""}, {0, 3, ""}, {1, 1, ""}, {0, 2, "n0 went back from 3 to 2"}, {0, 3, ""}, {0, 4, ""},
	} {
		err := commit.Observe(tt.node, tt.value)
		if tt.want == "" && err != nil || tt.want != "" && (err == nil || err.Error() != tt.want) {
			t.Errorf("%v %d: err = %v, want %q", tt.node, tt.value, err, tt.want)
		}
	}
	commit.Forget(0)
	if err := commit.Observe(0, 0); err != nil {
		t.Errorf("after Forget: %v", err)
	}
	if err := commit.Observe(1, 0); err == nil {
		t.Error("Forget dropped another key too")
	}
}

func TestProgress(t *testing.T) {
	tests := []struct {
		name string
		at   []time.Duration // when the count goes up
		fail bool
	}{
		{"never", nil, true},
		{"before only", []time.Duration{time.Second, 2 * time.Second}, true},
		{"in time", []time.Duration{time.Second, 12 * time.Second}, false},
		{"at the deadline", []time.Duration{15 * time.Second}, false},
		{"too late", []time.Duration{16 * time.Second}, true},
	}
	for _, tt := range tests {
		s, err := sim.New(sim.Config{})
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, at := range tt.at {
			s.At(at, "count", func() { n++ })
		}
		s.At(20*time.Second, "end", func() {})
		c := New(s)
		c.Progress("it goes on", 10*time.Second, 5*time.Second, func() int { return n })
		if p := c.Pending(); len(p) != 1 || p[0] != "it goes on" {
			t.Errorf("%s: pending %q", tt.name, p)
		}
		res := s.Run()
		if (res.Failure != nil) != tt.fail {
			t.Errorf("%s: failure %v", tt.name, res.Failure)
		}
		if f := res.Failure; f != nil && (f.Check != "it goes on" || f.At != 15*time.Second) {
			t.Errorf("%s: %v", tt.name, f)
		}
		if !tt.fail && len(c.Pending()) != 0 {
			t.Errorf("%s: still pending", tt.name)
		}
	}
}

func TestProgressWithoutCount(t *testing.T) {
	s, err := sim.New(sim.Config{})
	if err != nil {
		t.Fatal(err)
	}
	New(s).Progress("nothing", 0, time.Second, nil)
	if f := s.Run().Failure; f == nil || f.Kind != sim.FailMisuse {
		t.Errorf("failure %v", f)
	}
}
