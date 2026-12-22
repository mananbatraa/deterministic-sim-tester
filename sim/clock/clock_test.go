package clock

import (
	"fmt"
	"math"
	"math/big"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

const ms = time.Millisecond

// funcNode is a Node assembled from optional functions.
type funcNode struct {
	start func(sim.Context)
	timer func(sim.Context, string)
}

func (n funcNode) Start(ctx sim.Context) {
	if n.start != nil {
		n.start(ctx)
	}
}
func (n funcNode) Receive(sim.Context, sim.NodeID, sim.Message) {}
func (n funcNode) Timer(ctx sim.Context, _ sim.TimerID, tag string) {
	if n.timer != nil {
		n.timer(ctx, tag)
	}
}

func newRun(t testing.TB, seed uint64, cfg Config, nodes ...funcNode) (*sim.Sim, *Clocks) {
	t.Helper()
	f, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := sim.New(sim.Config{Seed: seed, Clock: f})
	if err != nil {
		t.Fatal(err)
	}
	c, ok := Of(s)
	if !ok {
		t.Fatal("Of does not find the clocks")
	}
	for _, n := range nodes {
		s.AddNode("n", func(sim.NodeID) sim.Node { return n })
	}
	return s, c
}

func inject(t testing.TB, c *Clocks, f Fault) sim.FaultID {
	t.Helper()
	id, err := c.Inject(f)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func mustPass(t testing.TB, res sim.Result) {
	t.Helper()
	if res.Failure != nil {
		t.Fatalf("%v\n%s", res.Failure, res.Failure.Stack)
	}
}

func TestScaleMatchesBigArithmetic(t *testing.T) {
	r := rng.New(1)
	limit := big.NewInt(math.MaxInt64)
	check := func(d time.Duration, drift PPB) {
		t.Helper()
		rate, b := big.NewInt(int64(billion+drift)), big.NewInt(billion)
		x := new(big.Int).Mul(big.NewInt(int64(d)), rate)
		down := new(big.Int).Quo(x, b)
		if down.Cmp(limit) > 0 {
			down = limit
		}
		if got := scale(d, drift); int64(got) != down.Int64() {
			t.Fatalf("scale(%d, %d) = %d, want %v", d, int64(drift), got, down)
		}
		x.Mul(big.NewInt(int64(d)), b)
		x.Add(x, new(big.Int).Sub(rate, big.NewInt(1)))
		up := x.Quo(x, rate)
		if up.Cmp(limit) > 0 {
			up = limit
		}
		if got := unscale(d, drift); int64(got) != up.Int64() {
			t.Fatalf("unscale(%d, %d) = %d, want %v", d, int64(drift), got, up)
		}
	}
	for _, d := range []time.Duration{0, 1, 2, 9, 10, 11, billion - 1, billion, math.MaxInt64 / 2, math.MaxInt64 - 1, math.MaxInt64} {
		for _, drift := range []PPB{MinDrift, -1, 0, 1, 50 * PPM, MaxDrift} {
			check(d, drift)
		}
	}
	for range 50_000 {
		d := time.Duration(r.Uint64() >> (1 + r.Intn(62)))
		check(d, PPB(r.IntRange(int(MinDrift), int(MaxDrift))))
	}
	if scale(-5, 7) != 0 || unscale(-5, 7) != 0 {
		t.Error("negative spans must count as zero")
	}
}

func TestZeroConfigIsPerfect(t *testing.T) {
	s, c := newRun(t, 1, Config{}, funcNode{timer: func(ctx sim.Context, _ string) {
		if ctx.Now() != time.Hour || !ctx.Wall().Equal(sim.Epoch.Add(time.Hour)) {
			t.Errorf("now %v, wall %v", ctx.Now(), ctx.Wall())
		}
	}, start: func(ctx sim.Context) { ctx.SetTimer(time.Hour, "") }})
	res := s.Run()
	mustPass(t, res)
	if res.Time != time.Hour || c.Error(0) != 0 || c.Drift(0) != 0 {
		t.Errorf("time %v, error %v, drift %v", res.Time, c.Error(0), c.Drift(0))
	}
}

func TestFixedClocks(t *testing.T) {
	var fired [3]time.Duration
	var s *sim.Sim
	node := funcNode{
		start: func(ctx sim.Context) { ctx.SetTimer(time.Second, "") },
		timer: func(ctx sim.Context, _ string) {
			fired[ctx.ID()] = s.Now()
			if ctx.Now() != time.Second {
				t.Errorf("%v: timer fired at local time %v", ctx.ID(), ctx.Now())
			}
		},
	}
	s, c := newRun(t, 1, Config{Fixed: []Setting{
		{Offset: time.Minute},
		{Offset: -time.Minute, Drift: 1_000_000_000}, // twice as fast
		{Drift: -500_000_000},                        // half as fast
	}}, node, node, node)
	mustPass(t, s.Run())
	if want := [3]time.Duration{time.Second, time.Second / 2, 2 * time.Second}; fired != want {
		t.Errorf("fired at %v, want %v", fired, want)
	}
	// Two seconds in.
	for id, want := range []time.Duration{time.Minute, -time.Minute + 2*time.Second, -time.Second} {
		if got := c.Error(sim.NodeID(id)); got != want {
			t.Errorf("n%d is off by %v, want %v", id, got, want)
		}
	}
}

func TestConfigBoundsAreRespectedAndUsed(t *testing.T) {
	cfg := Config{MaxOffset: 10 * ms, MaxDrift: 50 * PPM}
	var minO, maxO time.Duration
	var minD, maxD PPB
	for seed := range uint64(300) {
		_, c := newRun(t, seed, cfg, funcNode{}, funcNode{})
		if a, b := c.Error(0), c.Error(1); a == b {
			t.Errorf("seed %d: both nodes have offset %v", seed, a)
		}
		minO, maxO = min(minO, c.Error(0)), max(maxO, c.Error(0))
		minD, maxD = min(minD, c.Drift(0)), max(maxD, c.Drift(0))
	}
	if minO < -10*ms || maxO > 10*ms || minO > -9*ms || maxO < 9*ms {
		t.Errorf("offsets span [%v, %v]", minO, maxO)
	}
	if minD < -50*PPM || maxD > 50*PPM || minD > -45*PPM || maxD < 45*PPM {
		t.Errorf("drifts span [%v, %v]", minD, maxD)
	}
}

// A node's clock depends on the seed and its ID, not on its peers or on when
// it is first read.
func TestClocksAreIndependent(t *testing.T) {
	_, a := newRun(t, 9, Hostile(), funcNode{}, funcNode{}, funcNode{})
	_, b := newRun(t, 9, Hostile(), funcNode{}, funcNode{}, funcNode{})
	want := []time.Duration{a.Error(0), a.Error(1), a.Error(2)}
	if got := []time.Duration{b.Error(2), b.Error(0), b.Error(1)}; !slices.Equal(got, []time.Duration{want[2], want[0], want[1]}) {
		t.Errorf("offsets %v and %v", want, got)
	}
}

func TestJumpMovesOnlyTheWallClock(t *testing.T) {
	var firedAt time.Duration
	s, c := newRun(t, 1, Config{}, funcNode{
		start: func(ctx sim.Context) { ctx.SetTimer(10*time.Second, "") },
		timer: func(ctx sim.Context, _ string) { firedAt = ctx.Now() },
	}, funcNode{})
	var id sim.FaultID
	s.At(time.Second, "jump", func() { id = inject(t, c, Fault{Nodes: []sim.NodeID{0}, Jump: -time.Hour}) })
	s.RunUntil(5 * time.Second)
	if c.Error(0) != -time.Hour || c.Error(1) != 0 || c.Now(0, s.Now()) != 5*time.Second {
		t.Errorf("errors %v %v, now %v", c.Error(0), c.Error(1), c.Now(0, s.Now()))
	}
	if !c.Clear(id) || c.Clear(id) || c.Error(0) != 0 {
		t.Errorf("after Clear the error is %v", c.Error(0))
	}
	mustPass(t, s.Run())
	if firedAt != 10*time.Second {
		t.Errorf("timer fired at %v", firedAt)
	}
}

// A change of speed moves timers that are already armed.
func TestDriftFaultRetimesArmedTimers(t *testing.T) {
	var fired []string
	var s *sim.Sim
	s, c := newRun(t, 1, Config{}, funcNode{
		start: func(ctx sim.Context) {
			ctx.SetTimer(4*time.Second, "b1")
			ctx.SetTimer(time.Second, "a")
			ctx.SetTimer(4*time.Second, "b2")
			ctx.CancelTimer(ctx.SetTimer(4*time.Second, "cancelled"))
			ctx.SetTimer(10*time.Second, "c")
		},
		timer: func(ctx sim.Context, tag string) {
			fired = append(fired, fmt.Sprint(tag, " ", ctx.Now(), " ", s.Now()))
		},
	})
	var id sim.FaultID
	s.At(2*time.Second, "fast", func() { id = inject(t, c, Fault{Everywhere: true, Drift: MaxDrift}) })
	s.At(4*time.Second, "normal", func() { c.Clear(id) })
	mustPass(t, s.Run())
	// Local time is 2 s at 2 s and 6 s at 4 s.
	want := []string{"a 1s 1s", "b1 4s 3s", "b2 4s 3s", "c 10s 8s"}
	if !slices.Equal(fired, want) {
		t.Errorf("fired %v, want %v", fired, want)
	}
	if c.Error(0) != 2*time.Second {
		t.Errorf("the gained time is gone: %v", c.Error(0))
	}
}

func TestDriftFaultWhilePaused(t *testing.T) {
	var fired []string
	s, c := newRun(t, 1, Config{}, funcNode{
		start: func(ctx sim.Context) {
			ctx.SetTimer(time.Second, "due")
			ctx.SetTimer(9*time.Second, "later")
		},
		timer: func(_ sim.Context, tag string) { fired = append(fired, tag) },
	})
	s.At(ms, "pause", func() { s.Pause(0) })
	s.At(2*time.Second, "slow", func() { inject(t, c, Fault{Everywhere: true, Drift: -500_000_000}) })
	s.At(3*time.Second, "resume", func() { s.Resume(0) })
	res := s.Run()
	mustPass(t, res)
	if !slices.Equal(fired, []string{"due", "later"}) || res.Time != 16*time.Second {
		t.Errorf("fired %v, ended at %v", fired, res.Time)
	}
}

func TestFaultsAddUpAndAreClamped(t *testing.T) {
	s, c := newRun(t, 1, Config{Fixed: []Setting{{Offset: 1, Drift: 5}}}, funcNode{})
	a := inject(t, c, Fault{Everywhere: true, Jump: 100, Drift: 700_000_000})
	b := inject(t, c, Fault{Nodes: []sim.NodeID{0, 0}, Jump: -30, Drift: 700_000_000})
	if c.Error(0) != 71 || c.Drift(0) != MaxDrift {
		t.Errorf("error %v, drift %v", c.Error(0), c.Drift(0))
	}
	if got := c.ActiveFaults(); !slices.Equal(got, []sim.FaultID{a, b}) || s.ActiveFaults() != 2 {
		t.Errorf("active: %v", got)
	}
	c.Clear(a)
	if c.Error(0) != -29 || c.Drift(0) != 700_000_005 {
		t.Errorf("error %v, drift %v", c.Error(0), c.Drift(0))
	}
	inject(t, c, Fault{Everywhere: true, Drift: MinDrift})
	inject(t, c, Fault{Everywhere: true, Drift: MinDrift})
	if c.Drift(0) != MinDrift {
		t.Errorf("drift %v", c.Drift(0))
	}
	if c.Heal() != 3 || c.Drift(0) != 5 || c.Error(0) != 1 || s.ActiveFaults() != 0 {
		t.Errorf("after Heal: drift %v, error %v", c.Drift(0), c.Error(0))
	}
}

// A node added while a fault is active reads the same whether or not its
// clock was looked at before the fault changed again.
func TestNodeAddedDuringFault(t *testing.T) {
	run := func(peek bool, change func(c *Clocks)) time.Duration {
		s, c := newRun(t, 3, Hostile())
		s.At(time.Second, "", func() { inject(t, c, Fault{Everywhere: true, Drift: 1000 * PPM, Jump: time.Second}) })
		s.At(2*time.Second, "", func() {
			id := s.AddNode("late", func(sim.NodeID) sim.Node { return funcNode{} })
			if peek {
				c.Error(id)
			}
		})
		s.At(3*time.Second, "", func() { change(c) })
		mustPass(t, s.RunUntil(5*time.Second))
		return c.Error(0)
	}
	for i, change := range []func(c *Clocks){
		func(c *Clocks) { inject(t, c, Fault{Everywhere: true, Drift: 2000 * PPM}) },
		func(c *Clocks) { c.Heal() },
	} {
		if a, b := run(false, change), run(true, change); a != b {
			t.Errorf("change %d: error %v or %v", i, a, b)
		}
	}
}

func TestSynchronize(t *testing.T) {
	s, c := newRun(t, 1, Config{Fixed: []Setting{{Offset: time.Hour, Drift: 1000 * PPM}}}, funcNode{})
	s.RunUntil(1000 * time.Second)
	mono := c.Now(0, s.Now())
	if c.Error(0) != time.Hour+time.Second {
		t.Fatalf("error %v", c.Error(0))
	}
	c.Synchronize(0)
	if c.Error(0) != 0 || c.Now(0, s.Now()) != mono {
		t.Errorf("error %v, monotonic clock moved by %v", c.Error(0), c.Now(0, s.Now())-mono)
	}
	s.RunUntil(2000 * time.Second)
	if c.Error(0) != time.Second {
		t.Errorf("a second later in drift the error is %v", c.Error(0))
	}
	id := inject(t, c, Fault{Everywhere: true, Jump: time.Minute})
	c.Synchronize(0)
	if c.Error(0) != time.Minute {
		t.Errorf("the jump of an active fault is gone: %v", c.Error(0))
	}
	c.Clear(id)
	if c.Error(0) != 0 {
		t.Errorf("error %v", c.Error(0))
	}
}

func TestFaultsAreTraced(t *testing.T) {
	var rec trace.Recorder
	f, _ := New(Config{})
	s, err := sim.New(sim.Config{Clock: f, Trace: &rec})
	if err != nil {
		t.Fatal(err)
	}
	s.AddNode("a", func(sim.NodeID) sim.Node { return funcNode{} })
	s.AddNode("b", func(sim.NodeID) sim.Node { return funcNode{} })
	c, _ := Of(s)
	c.Clear(inject(t, c, Fault{Name: "leap", Nodes: []sim.NodeID{1, 0}, Jump: time.Second, Drift: -1500}))
	inject(t, c, Fault{Everywhere: true, Drift: 2 * PPM})
	var got []string
	for _, e := range rec.Events {
		got = append(got, fmt.Sprintf("%v %s %s", e.Kind, e.Name, e.Detail))
	}
	want := []string{
		"fault-start leap jump +1s, drift -1.500ppm: n0 n1", "fault-end leap ",
		"fault-start clock fault drift +2ppm: all nodes",
	}
	if !slices.Equal(got, want) {
		t.Errorf("trace %q", got)
	}
}

func TestValidation(t *testing.T) {
	for want, cfg := range map[string]Config{
		"MaxOffset is negative":    {MaxOffset: -1},
		"beyond the limit":         {MaxOffset: math.MaxInt64},
		"MaxDrift is":              {MaxDrift: -1},
		"between 0 and":            {MaxDrift: MaxDrift},
		"fixed clock 1: Drift is":  {Fixed: []Setting{{}, {Drift: MinDrift - 1}}},
		"fixed clock 0: Offset is": {Fixed: []Setting{{Offset: math.MinInt64}}},
	} {
		if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("New(%+v): %v, want %q", cfg, err, want)
		}
	}
	s, c := newRun(t, 1, Config{}, funcNode{})
	for want, f := range map[string]Fault{
		"no nodes given":   {Jump: 1},
		"both Nodes and":   {Jump: 1, Everywhere: true, Nodes: []sim.NodeID{0}},
		"unknown node n1":  {Jump: 1, Nodes: []sim.NodeID{1}},
		"unknown node n-1": {Jump: 1, Nodes: []sim.NodeID{-1}},
		"no effect":        {Everywhere: true},
		"Jump is":          {Everywhere: true, Jump: math.MaxInt64},
		"Drift is":         {Everywhere: true, Drift: MaxDrift + 1},
	} {
		if _, err := c.Inject(f); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Inject(%+v): %v, want %q", f, err, want)
		}
	}
	if s.ActiveFaults() != 0 {
		t.Error("a rejected fault was started")
	}
	plain, err := sim.New(sim.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := Of(plain); ok {
		t.Error("Of found clocks in a run without them")
	}
	for _, cfg := range []Config{NTP(), Hostile()} {
		if _, err := New(cfg); err != nil {
			t.Error(err)
		}
	}
}

func TestExtremeTimersSaturate(t *testing.T) {
	for _, drift := range []PPB{MinDrift, 0, 7, MaxDrift} {
		s, c := newRun(t, 1, Config{Fixed: []Setting{{Drift: drift}}}, funcNode{
			start: func(ctx sim.Context) { ctx.SetTimer(math.MaxInt64, "never"); ctx.SetTimer(-5, "now") },
		})
		inject(t, c, Fault{Everywhere: true, Drift: 3})
		mustPass(t, s.RunUntil(time.Hour))
		if s.Pending() != 1 {
			t.Errorf("drift %v: %d timers left", drift, s.Pending())
		}
	}
}

// chaos runs nodes with random timers while clocks drift, jump and get
// synchronised, and checks every reading and every timer against the rules.
func chaos(fail func(format string, args ...any)) func(s *sim.Sim) error {
	return func(s *sim.Sim) error {
		const end = 20 * time.Second
		c, _ := Of(s)
		type armed struct{ due, setAt time.Duration }
		for range 3 {
			s.AddNode("n", func(sim.NodeID) sim.Node {
				pending := map[string]armed{}
				last, n := time.Duration(-1), 0
				look := func(ctx sim.Context) {
					if ctx.Now() < last {
						fail("%v: monotonic clock went from %v to %v", ctx.ID(), last, ctx.Now())
					}
					last = ctx.Now()
					ctx.Logf("%v %v", ctx.Now(), ctx.Wall())
				}
				arm := func(ctx sim.Context) {
					n++
					tag, d := fmt.Sprint(n), ctx.Rand().Duration(0, time.Second)
					pending[tag] = armed{ctx.Now() + d, s.Now()}
					ctx.SetTimer(d, tag)
				}
				return funcNode{
					start: func(ctx sim.Context) { look(ctx); arm(ctx); arm(ctx); arm(ctx) },
					timer: func(ctx sim.Context, tag string) {
						look(ctx)
						due, setAt := pending[tag].due, pending[tag].setAt
						if ctx.Now() < due {
							fail("%v: timer due at %v fired at %v", ctx.ID(), due, ctx.Now())
						}
						if c.When(ctx.ID(), setAt, due) < s.Now() {
							fail("%v: timer due at %v fired late, at %v", ctx.ID(), due, ctx.Now())
						}
						delete(pending, tag)
						if s.Now() < end {
							arm(ctx)
						}
					},
				}
			})
		}
		r := s.Rand("faults")
		for range 12 {
			f := Fault{Nodes: []sim.NodeID{sim.NodeID(r.Intn(3))}, Drift: PPB(r.IntRange(-600_000_000, 600_000_000))}
			if r.Chance(0.5) {
				f = Fault{Everywhere: true, Jump: r.Duration(-time.Hour, time.Hour), Drift: 1}
			}
			from := r.Duration(0, end)
			s.At(from, "inject", func() {
				id, err := c.Inject(f)
				if err != nil {
					fail("%v", err)
				}
				s.At(from+r.Duration(0, 5*time.Second), "clear", func() { c.Clear(id) })
			})
			s.At(r.Duration(0, end), "ntp", func() { c.Synchronize(sim.NodeID(r.Intn(3))) })
		}
		return nil
	}
}

func TestLawsUnderChaos(t *testing.T) {
	hashes := map[trace.Hash]bool{}
	const seeds = 100
	for seed := range uint64(seeds) {
		f, err := New(Hostile())
		if err != nil {
			t.Fatal(err)
		}
		res, err := sim.CheckDeterminism(sim.Config{Seed: seed, Clock: f}, chaos(func(format string, args ...any) {
			t.Errorf("seed %d: "+format, append([]any{seed}, args...)...)
		}))
		if err != nil {
			t.Fatal(err)
		}
		mustPass(t, res)
		hashes[res.Hash] = true
	}
	if len(hashes) != seeds {
		t.Errorf("%d seeds gave %d executions", seeds, len(hashes))
	}
}

// The same seed must behave the same on every platform and in every version,
// unless a commit says why not.
func TestGoldenHash(t *testing.T) {
	f, err := New(Hostile())
	if err != nil {
		t.Fatal(err)
	}
	s, err := sim.New(sim.Config{Seed: 42, Clock: f})
	if err != nil {
		t.Fatal(err)
	}
	if err := chaos(t.Errorf)(s); err != nil {
		t.Fatal(err)
	}
	const want = "d7a498294a70aa3fb5632a2c3de7d141"
	if got := s.Run().Hash.String(); got != want {
		t.Errorf("hash = %s, want %s", got, want)
	}
}

func FuzzWhenInvertsNow(f *testing.F) {
	f.Add(int64(5), int64(-7), int64(100))
	f.Add(int64(0), int64(MaxDrift), int64(1))
	f.Add(int64(time.Hour), int64(MinDrift), int64(time.Hour))
	f.Fuzz(func(t *testing.T, from, drift, due int64) {
		from &= math.MaxInt64 >> 8
		due &= math.MaxInt64 >> 8
		k := &clock{from: time.Duration(from), local: time.Duration(from / 2), drift: PPB(drift % int64(-MinDrift))}
		c := &Clocks{nodes: []*clock{k}}
		at := c.When(0, k.from, time.Duration(due))
		if got := k.now(at); got < time.Duration(due) {
			t.Fatalf("at %v the clock reads %v, before %v", at, got, due)
		}
		if at > k.from && k.now(at-1) >= time.Duration(due) {
			t.Fatalf("the clock reached %v before %v", due, at)
		}
	})
}
