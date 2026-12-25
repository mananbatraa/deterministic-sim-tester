package fault

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// busy uses everything that a fault can disturb: it sends numbered packets to
// random peers, reads both clocks and writes a file. It never answers, so its
// load does not depend on the network.
type busy struct {
	sent int
	last time.Duration
	rare int
}

const busyFile = "journal"

type packet struct {
	N    int
	Wall int64
}

func (b *busy) Start(ctx sim.Context) {
	_ = ctx.Disk().Create(busyFile) // it may exist, or the disk may be broken
	ctx.Disk().SyncDir(nil)
	ctx.SetTimer(0, "tick")
}

func (b *busy) Receive(sim.Context, sim.NodeID, sim.Message) {}

func (b *busy) Timer(ctx sim.Context, _ sim.TimerID, _ string) {
	if ctx.Now() < b.last {
		ctx.Failf("the monotonic clock went back")
	}
	b.last = ctx.Now()
	if ctx.Now() >= 20*time.Second {
		return
	}
	b.sent++
	r := ctx.Rand()
	ctx.Send(rng.Pick(r, ctx.Nodes()), packet{b.sent, ctx.Wall().UnixNano()})
	if _, err := ctx.Disk().Append(busyFile, make([]byte, r.Intn(100))); err == nil {
		ctx.Disk().Sync(busyFile, nil)
	}
	if ctx.Buggify("busy") {
		b.rare++
	}
	ctx.SetTimer(r.Duration(20*ms, 80*ms), "tick")
}

// world returns the configuration of a run that supports every fault.
func world(t testing.TB, seed uint64) sim.Config {
	t.Helper()
	n, err1 := net.New(net.Config{Default: net.LAN()})
	c, err2 := clock.New(clock.Config{MaxOffset: 50 * ms, MaxDrift: 100 * clock.PPM})
	d, err3 := disk.New(disk.SSD())
	for _, err := range []error{err1, err2, err3} {
		if err != nil {
			t.Fatal(err)
		}
	}
	return sim.Config{Seed: seed, MaxTime: 30 * time.Second, Network: n, Clock: c, Disk: d}
}

func addBusy(s *sim.Sim, nodes int) {
	for range nodes {
		s.AddNode("busy", func(sim.NodeID) sim.Node { return &busy{} })
	}
}

func start(t testing.TB, cfg sim.Config, nodes int, p Plan) *sim.Sim {
	t.Helper()
	s, err := sim.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	addBusy(s, nodes)
	if err := p.Apply(s); err != nil {
		t.Fatal(err)
	}
	return s
}

// states returns one letter per node: u(p), d(own), p(aused).
func states(s *sim.Sim) string {
	out := ""
	for _, id := range s.Nodes() {
		switch {
		case s.Status(id) != sim.StatusUp:
			out += "d"
		case s.Paused(id):
			out += "p"
		default:
			out += "u"
		}
	}
	return out
}

// timeline runs a plan and returns the states of the nodes in the middle of
// every second.
func timeline(t *testing.T, nodes, seconds int, p Plan) string {
	t.Helper()
	s := start(t, world(t, 1), nodes, p)
	var out []string
	for i := range seconds {
		if res := s.RunUntil(time.Duration(i)*time.Second + 500*ms); res.Failure != nil {
			t.Fatal(res.Failure)
		}
		out = append(out, states(s))
	}
	return strings.Join(out, " ")
}

func TestProcessFaultsOverlap(t *testing.T) {
	sec := func(n int) time.Duration { return time.Duration(n) * time.Second }
	for _, tt := range []struct {
		name string
		plan Plan
		want string
	}{
		{"one crash", Plan{Faults: []Fault{{At: sec(1), For: sec(2), Crash: ids(1)}}}, "uu ud ud uu uu uu uu"},
		{"kill", Plan{Faults: []Fault{{At: sec(1), For: sec(2), Kill: ids(0, 1)}}}, "uu dd dd uu uu uu uu"},
		{"shutdown without a handler", Plan{Faults: []Fault{{At: sec(1), For: sec(2), Stop: ids(0, 1)}}}, "uu dd dd uu uu uu uu"},
		{"pause", Plan{Faults: []Fault{{At: sec(1), For: sec(2), Pause: ids(0)}}}, "uu pu pu uu uu uu uu"},
		{"forever", Plan{Faults: []Fault{{At: sec(2), Crash: ids(0)}}}, "uu uu du du du du du"},
		{"until healed", Plan{Heal: sec(4), Faults: []Fault{{At: sec(2), Crash: ids(0)}, {At: sec(1), For: sec(9), Pause: ids(1)}}},
			"uu up dp dp uu uu uu"},
		{"crashes that overlap", Plan{Faults: []Fault{
			{At: sec(1), For: sec(2), Crash: ids(0)}, {At: sec(2), For: sec(3), Kill: ids(0)},
		}}, "uu du du du du uu uu"},
		{"one within the other", Plan{Faults: []Fault{
			{At: sec(1), For: sec(4), Crash: ids(0)}, {At: sec(2), For: sec(1), Crash: ids(0, 1)},
		}}, "uu du dd du du uu uu"},
		{"back to back", Plan{Faults: []Fault{
			{At: sec(1), For: sec(1), Crash: ids(0)}, {At: sec(2), For: sec(1), Crash: ids(0)},
		}}, "uu du du uu uu uu uu"},
		{"shutdown of a node that is down", Plan{Faults: []Fault{
			{At: sec(1), For: sec(2), Crash: ids(0)}, {At: sec(2), For: sec(3), Stop: ids(0)},
		}}, "uu du du du du uu uu"},
		{"pauses that overlap", Plan{Faults: []Fault{
			{At: sec(1), For: sec(2), Pause: ids(0)}, {At: sec(2), For: sec(3), Pause: ids(0)},
		}}, "uu pu pu pu pu uu uu"},
		{"a crash ends the pause of the old process", Plan{Faults: []Fault{
			{At: sec(1), For: sec(5), Pause: ids(0)}, {At: sec(2), For: sec(1), Crash: ids(0)},
		}}, "uu pu du uu uu uu uu"},
		{"and a new pause holds the new process", Plan{Faults: []Fault{
			{At: sec(0), For: sec(4), Pause: ids(0)}, {At: sec(1), For: sec(1), Crash: ids(0)}, {At: sec(3), For: sec(3), Pause: ids(0)},
		}}, "pu du uu pu pu pu uu"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := timeline(t, 2, 7, tt.plan); got != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
		})
	}
}

// slowToStop takes some time to finish, and then says so and does nothing more.
type slowToStop struct {
	busy
	needs time.Duration
	now   func() time.Duration // true time
	log   *[]string
}

func (n *slowToStop) Terminate(ctx sim.Context) bool {
	*n.log = append(*n.log, fmt.Sprint("asked at ", n.now()))
	ctx.SetTimer(n.needs, "finished")
	return true
}

func (n *slowToStop) Timer(ctx sim.Context, id sim.TimerID, tag string) {
	if tag != "finished" {
		n.busy.Timer(ctx, id, tag)
		return
	}
	*n.log = append(*n.log, fmt.Sprint("finished at ", n.now().Round(ms)))
}

// A node that wants to do something before it ends has as long as the fault lasts.
func TestShutdownGivesTime(t *testing.T) {
	for _, tt := range []struct {
		needs time.Duration
		plan  Plan
		want  []string
	}{
		{500 * ms, Plan{Faults: []Fault{{At: time.Second, For: 2 * time.Second, Stop: ids(0)}}}, []string{"asked at 1s", "finished at 1.5s"}},
		{3 * time.Second, Plan{Faults: []Fault{{At: time.Second, For: 2 * time.Second, Stop: ids(0)}}}, []string{"asked at 1s"}},
		{3 * time.Second, Plan{Heal: 2 * time.Second, Faults: []Fault{{At: time.Second, Stop: ids(0)}}}, []string{"asked at 1s"}},
		{100 * ms, Plan{Faults: []Fault{ // a paused process does not see the request
			{At: time.Second, For: 2 * time.Second, Pause: ids(0)}, {At: 2 * time.Second, For: 5 * time.Second, Stop: ids(0)},
		}}, []string{"asked at 3s", "finished at 3.1s"}},
		{100 * ms, Plan{Faults: []Fault{
			{At: time.Second, For: 5 * time.Second, Pause: ids(0)}, {At: 2 * time.Second, For: time.Second, Stop: ids(0)},
		}}, nil},
	} {
		s, err := sim.New(world(t, 1))
		if err != nil {
			t.Fatal(err)
		}
		var log []string
		s.AddNode("slow", func(sim.NodeID) sim.Node { return &slowToStop{needs: tt.needs, now: s.Now, log: &log} })
		if err := tt.plan.Apply(s); err != nil {
			t.Fatal(err)
		}
		if res := s.RunUntil(10 * time.Second); res.Failure != nil {
			t.Fatal(res.Failure)
		}
		if !slices.Equal(log, tt.want) {
			t.Errorf("%v\ngot  %q\nwant %q", tt.plan, log, tt.want)
		}
		if boots := s.Stats().Boots; boots != 2 || states(s) != "u" {
			t.Errorf("%v\n%d boots, state %s", tt.plan, boots, states(s))
		}
	}
}

func TestCrashCutsThePowerAndKillDoesNot(t *testing.T) {
	for _, tt := range []struct {
		fault Fault
		want  string
	}{{Fault{Crash: ids(0)}, ""}, {Fault{Kill: ids(0)}, "unsynced"}} {
		f, err := disk.New(disk.Config{Crash: disk.CrashLoseAll})
		if err != nil {
			t.Fatal(err)
		}
		s, err := sim.New(sim.Config{Disk: f})
		if err != nil {
			t.Fatal(err)
		}
		s.AddNode("writer", func(sim.NodeID) sim.Node { return &busy{} })
		s.RunUntil(0)
		s.Invoke(0, 0, "write", func(ctx sim.Context, _ sim.Node) {
			if err := ctx.Disk().Create("f"); err != nil {
				t.Error(err)
			}
			if _, err := ctx.Disk().Append("f", []byte("unsynced")); err != nil {
				t.Error(err)
			}
		})
		tt.fault.At = 0
		if err := (Plan{Faults: []Fault{tt.fault}}).Apply(s); err != nil {
			t.Fatal(err)
		}
		s.RunUntil(0)
		ds, _ := disk.Of(s)
		if got, _ := ds.Content(0, "f"); string(got) != tt.want {
			t.Errorf("%v left %q, want %q", tt.fault, got, tt.want)
		}
	}
}

func TestDeviceFaultsReachTheirDevices(t *testing.T) {
	link := net.Link{From: 0, To: 1}
	p := Plan{Heal: 5 * time.Second, Faults: []Fault{
		{At: time.Second, For: time.Second, Net: &net.Fault{Links: []net.Link{link}, Block: true}},
		{At: time.Second, For: time.Second, Clock: &clock.Fault{Nodes: ids(1), Jump: time.Hour}},
		{At: time.Second, For: time.Second, Disk: &disk.Fault{Nodes: ids(0), WriteError: 1}},
		{At: 3 * time.Second, Flip: &Flip{Node: 1, File: busyFile, Bits: 2}},
		{At: 3 * time.Second, Flip: &Flip{Node: 1, File: "missing", Bits: 1}},
		{At: 3 * time.Second, Clock: &clock.Fault{Everywhere: true, Drift: 1000 * clock.PPM}},
	}}
	cfg := world(t, 3)
	rec := &trace.Recorder{}
	cfg.Trace = rec
	s := start(t, cfg, 2, p)
	n, _ := net.Of(s)
	c, _ := clock.Of(s)
	d, _ := disk.Of(s)
	check := func(at time.Duration, broken bool, drifting bool) {
		t.Helper()
		before := d.Stats(0).WriteErrors
		s.RunUntil(at)
		if n.Connected(link) == broken || (c.Error(1) > time.Minute) != broken || (d.Stats(0).WriteErrors > before) != broken {
			t.Errorf("at %v: connected %v, clock off by %v, %d write errors", at, n.Connected(link), c.Error(1), d.Stats(0).WriteErrors)
		}
		if (c.Drift(0) > 500*clock.PPM) != drifting {
			t.Errorf("at %v: drift %v", at, c.Drift(0))
		}
	}
	check(500*ms, false, false)
	check(1500*ms, true, false)
	s.RunUntil(2100 * ms)
	check(2500*ms, false, false)
	check(4*time.Second, false, true)
	if got := d.Stats(1).FlippedBits; got != 2 {
		t.Errorf("%d bits flipped", got)
	}
	check(5*time.Second, false, false)
	if e := c.Error(0); e != 0 {
		t.Errorf("after healing the clock is off by %v", e)
	}
	noEffect := 0
	for _, e := range rec.Events {
		if e.Kind == trace.KindFaultStart && strings.HasPrefix(e.Detail, "no effect") {
			noEffect++
		}
	}
	if noEffect != 1 {
		t.Errorf("%d flips without effect in the trace, want 1", noEffect)
	}
}

func TestHealEndsEverything(t *testing.T) {
	p := Plan{Heal: 3 * time.Second, Buggify: &sim.Buggify{Activate: 1, Fire: 1}, Faults: []Fault{
		{At: time.Second, Net: &net.Fault{Everywhere: true, Block: true}},
		{At: time.Second, For: time.Hour, Pause: ids(0)},
	}}
	s := start(t, world(t, 1), 3, p)
	n, _ := net.Of(s)
	c, _ := clock.Of(s)
	d, _ := disk.Of(s)
	// Trouble from elsewhere ends too.
	s.At(2*time.Second, "sabotage", func() {
		_, err1 := n.Inject(net.Cut("other", []net.Link{{From: 0, To: 1}}))
		_, err2 := c.Inject(clock.Fault{Everywhere: true, Drift: 5000})
		_, err3 := d.Inject(disk.Fault{Everywhere: true, Full: true})
		if err1 != nil || err2 != nil || err3 != nil {
			t.Error(err1, err2, err3)
		}
		s.Crash(1)
		s.Pause(2)
	})
	s.RunUntil(3*time.Second - 1)
	if got := states(s); got != "pdp" || s.ActiveFaults() != 5 {
		t.Fatalf("before healing: %s, %d faults", got, s.ActiveFaults())
	}
	asked := s.BuggifyPoints()[0].Asked
	s.RunUntil(4 * time.Second)
	if got := states(s); got != "uuu" || s.ActiveFaults() != 0 {
		t.Errorf("after healing: %s, %d faults", got, s.ActiveFaults())
	}
	if p := s.BuggifyPoints()[0]; asked == 0 || p.Asked != asked {
		t.Errorf("buggify was asked %d times before healing and %d in all", asked, p.Asked)
	}
	// The end of the hour must not disturb anyone.
	if res := s.RunUntil(29 * time.Second); res.Failure != nil {
		t.Error(res.Failure)
	}
}

func TestApplyErrors(t *testing.T) {
	bare, err := sim.New(sim.Config{})
	if err != nil {
		t.Fatal(err)
	}
	addBusy(bare, 1)
	for _, tt := range []struct {
		fault Fault
		want  string
	}{
		{Fault{Net: &net.Fault{Everywhere: true, Block: true}}, "needs a run with a sim/net network"},
		{Fault{Clock: &clock.Fault{Everywhere: true, Jump: 1}}, "sim/clock"},
		{Fault{Disk: &disk.Fault{Everywhere: true, Full: true}}, "sim/disk"},
		{Fault{Flip: &Flip{Bits: 1}}, "sim/disk"},
		{Fault{Crash: ids(1)}, "unknown node"},
	} {
		pending := bare.Pending()
		p := Plan{Heal: 1, Buggify: &sim.Buggify{Activate: 1, Fire: 1}, Faults: []Fault{{Crash: ids(0)}, tt.fault}}
		if err := p.Apply(bare); err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%v: err = %v, want %q", tt.fault, err, tt.want)
		}
		if bare.Pending() != pending {
			t.Errorf("%v: a plan that was refused left events behind", tt.fault)
		}
	}
	if bare.RunUntil(time.Second); len(bare.BuggifyPoints()) != 0 {
		t.Error("a plan that was refused enabled buggify")
	}
}

func TestApplyKeepsItsOwnCopy(t *testing.T) {
	p := Plan{Faults: []Fault{{At: time.Second, Crash: ids(0)}}}
	s := start(t, world(t, 1), 2, p)
	p.Faults[0].Crash[0] = 1
	s.RunUntil(2 * time.Second)
	if got := states(s); got != "du" {
		t.Errorf("states %s", got)
	}
}

func everything() Profile {
	return Profile{Start: 500 * ms, End: 15 * time.Second, Kinds: all(), MaxDown: 2}
}

// auditRun runs a generated plan and compares the trace with what a naive
// reading of the plan says should have happened.
func auditRun(t testing.TB, seed uint64) error {
	const nodes = 5
	cfg := world(t, seed)
	rec := &trace.Recorder{}
	cfg.Trace = rec
	s, err := sim.New(cfg)
	if err != nil {
		return err
	}
	addBusy(s, nodes)
	profile := everything()
	plan, err := Unleash(s, profile)
	if err != nil {
		return err
	}
	res := s.Run()
	if res.Failure != nil {
		return fmt.Errorf("%w\n%s", res.Failure, res.Failure.Stack)
	}

	// Every fault has a start and an end in the trace at the right time.
	type span struct {
		name     string
		from, to time.Duration
	}
	var want, got []span
	stopped := func(id int, at time.Duration, crash bool) bool { // by the plan alone, strictly within a fault
		for _, f := range plan.Faults {
			end := f.At + f.For
			if f.For == 0 || end > plan.Heal {
				end = plan.Heal
			}
			hit := slices.Contains(f.Crash, sim.NodeID(id)) || slices.Contains(f.Kill, sim.NodeID(id)) || slices.Contains(f.Stop, sim.NodeID(id))
			if !crash {
				hit = slices.Contains(f.Pause, sim.NodeID(id))
			}
			if hit && f.At < at && at < end {
				return true
			}
		}
		return false
	}
	for _, f := range plan.Faults {
		end := f.At + f.For
		if f.Flip != nil {
			end = f.At
		} else if f.For == 0 || end > plan.Heal {
			end = plan.Heal
		}
		want = append(want, span{f.Name(), f.At, end})
	}
	open := map[uint64]int{}
	down, paused := [nodes]bool{}, [nodes]bool{}
	resumed := [nodes]time.Duration{}
	for i := range down {
		down[i] = true
	}
	for _, e := range rec.Events {
		switch e.Kind {
		case trace.KindFaultStart:
			open[e.Ref] = len(got)
			got = append(got, span{e.Name, e.At, -1})
		case trace.KindFaultEnd:
			got[open[e.Ref]].to = e.At
		case trace.KindBoot:
			down[e.Node] = false
			if stopped(e.Node, e.At, true) {
				return fmt.Errorf("%v: booted during a crash", e)
			}
		case trace.KindCrash:
			down[e.Node], paused[e.Node] = true, false
		case trace.KindPause:
			paused[e.Node] = true
		case trace.KindResume:
			paused[e.Node], resumed[e.Node] = false, e.At
			if stopped(e.Node, e.At, false) {
				return fmt.Errorf("%v: resumed during a pause", e)
			}
		case trace.KindSend, trace.KindTimerFire:
			// A request to end waits for a paused node, behind everything that came before it.
			if stopped(e.Node, e.At, true) && e.At != resumed[e.Node] || down[e.Node] || paused[e.Node] {
				return fmt.Errorf("%v: active while stopped", e)
			}
		case trace.KindBuggify:
			if e.At >= plan.Heal || plan.Buggify == nil {
				return fmt.Errorf("%v: buggify should be off", e)
			}
		}
		count := 0
		for i := range nodes {
			if e.At > 0 && (down[i] || paused[i]) {
				count++
			}
		}
		if count > profile.MaxDown {
			return fmt.Errorf("%v: %d nodes are down", e, count)
		}
		if e.At > plan.Heal && count > 0 {
			return fmt.Errorf("%v: a node is down after healing", e)
		}
	}
	order := func(a, b span) int {
		if d := a.from - b.from; d != 0 {
			return int(d)
		}
		if d := strings.Compare(a.name, b.name); d != 0 {
			return d
		}
		return int(a.to - b.to)
	}
	slices.SortFunc(want, order)
	slices.SortFunc(got, order)
	if !slices.Equal(want, got) {
		return fmt.Errorf("faults in the trace:\n%v\nin the plan:\n%v", got, want)
	}
	if s.ActiveFaults() != 0 {
		return fmt.Errorf("%d faults left", s.ActiveFaults())
	}
	return nil
}

func TestRunsFollowTheirPlan(t *testing.T) {
	t.Parallel()
	for seed := range uint64(300) {
		if err := auditRun(t, seed); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

func FuzzRunsFollowTheirPlan(f *testing.F) {
	f.Add(uint64(1 << 40))
	f.Fuzz(func(t *testing.T, seed uint64) {
		if err := auditRun(t, seed); err != nil {
			t.Fatal(err)
		}
	})
}

// A plan that went through JSON is the same plan, down to the last event.
func TestRunsReplayFromJSON(t *testing.T) {
	t.Parallel()
	seen := map[trace.Hash]bool{}
	for seed := range uint64(60) {
		setup := func(s *sim.Sim) error {
			addBusy(s, 5)
			_, err := Unleash(s, everything())
			return err
		}
		res, err := sim.CheckDeterminism(world(t, seed), setup)
		if err != nil {
			t.Fatal(err)
		}
		seen[res.Hash] = true

		p := everything()
		p.Nodes = ids(0, 1, 2, 3, 4)
		plan, err := Generate(seed, p)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(plan)
		if err != nil {
			t.Fatal(err)
		}
		var again Plan
		if err := json.Unmarshal(b, &again); err != nil {
			t.Fatal(err)
		}
		if replay := start(t, world(t, seed), 5, again).Run(); replay.Hash != res.Hash {
			t.Fatalf("seed %d: the plan replays differently from JSON", seed)
		}
	}
	if len(seen) != 60 {
		t.Errorf("60 seeds gave %d executions", len(seen))
	}
}
