package sim

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// halfClock runs at half speed until it is told to run at full speed.
type halfClock struct {
	s        *Sim
	switched time.Duration // 0: not yet
}

func (c *halfClock) Attach(s *Sim) { c.s = s }

func (c *halfClock) Now(_ NodeID, at time.Duration) time.Duration {
	if c.switched > 0 {
		return c.switched/2 + at - c.switched
	}
	return at / 2
}

func (c *halfClock) Wall(id NodeID, at time.Duration) time.Time { return Epoch.Add(-c.Now(id, at)) }

func (c *halfClock) When(_ NodeID, at, local time.Duration) time.Duration {
	if c.switched > 0 {
		return max(at, local-c.switched/2+c.switched)
	}
	if local > math.MaxInt64/2 {
		return math.MaxInt64
	}
	return max(at, 2*local)
}

func TestNodesLiveByTheirOwnClock(t *testing.T) {
	c := &halfClock{}
	s, _ := newSim(t, Config{Clock: func(*rng.Rand) Clock { return c }})
	if s.Clock() != Clock(c) || c.s != s {
		t.Fatal("the clock is not wired up")
	}
	var fired []string
	s.AddNode("a", always(&funcNode{
		start: func(ctx Context) {
			ctx.SetTimer(20, "late")
			ctx.SetTimer(5, "early")
			ctx.SetTimer(20, "late too")
		},
		timer: func(ctx Context, _ TimerID, tag string) {
			fired = append(fired, fmt.Sprint(tag, " ", int64(ctx.Now()), " ", int64(s.Now()), " ", int64(Epoch.Sub(ctx.Wall()))))
		},
	}))
	s.At(20, "speed up", func() { c.switched = 20; s.ClockChanged(0) })
	mustPass(t, s.Run())
	if want := []string{"early 5 10 5", "late 20 30 20", "late too 20 30 20"}; !slices.Equal(fired, want) {
		t.Errorf("fired %q, want %q", fired, want)
	}
	s.ClockChanged(7)
	_ = mustFail(t, s.Run(), FailMisuse)
}

func TestDefaultClockIsTrue(t *testing.T) {
	s, _ := newSim(t, Config{})
	s.AddNode("a", idle())
	s.Invoke(time.Hour, 0, "look", func(ctx Context, _ Node) {
		if ctx.Now() != time.Hour || !ctx.Wall().Equal(Epoch.Add(time.Hour)) {
			t.Errorf("now %v, wall %v", ctx.Now(), ctx.Wall())
		}
	})
	mustPass(t, s.Run())
}

func TestFactoriesThatReturnNil(t *testing.T) {
	for want, cfg := range map[string]Config{
		"Config.Clock": {Clock: func(*rng.Rand) Clock { return nil }},
		"Config.Disk":  {Disk: func(*rng.Rand) Disks { return nil }},
	} {
		if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", want, err)
		}
	}
}

func TestWithoutDisks(t *testing.T) {
	s, rec := newSim(t, Config{})
	s.AddNode("a", idle())
	var results []error
	s.Invoke(0, 0, "use", func(ctx Context, _ Node) {
		d := ctx.Disk()
		_, e1 := d.WriteAt("f", nil, 0)
		_, e2 := d.Append("f", nil)
		_, e3 := d.ReadAt("f", nil, 0)
		_, e4 := d.ReadFile("f")
		_, e5 := d.Size("f")
		for i, err := range []error{e1, e2, e3, e4, e5, d.Create("f"), d.Truncate("f", 0), d.Rename("f", "g"), d.Remove("f")} {
			if !errors.Is(err, ErrNoDisk) {
				t.Errorf("%d: %v", i, err)
			}
		}
		done := func(_ Context, err error) { results = append(results, err) }
		d.Sync("f", done)
		d.SyncDir(done)
		d.SyncDir(nil)
		if d.List() != nil || len(results) != 0 {
			t.Error("no disk, but it has files or syncs at once")
		}
	})
	mustPass(t, s.Run())
	if !slices.Equal(results, []error{ErrNoDisk, ErrNoDisk}) || len(ofKind(rec, trace.KindDiskDone)) != 3 {
		t.Errorf("syncs returned %v", results)
	}
	if s.Disks() != nil {
		t.Error("disks out of nowhere")
	}
	// Kill is an ordinary crash here, and there is no page cache to lose.
	if !s.Kill(0) || s.Kill(0) || s.Crash(0) {
		t.Error("Kill is wrong")
	}
	crashes := ofKind(rec, trace.KindCrash)
	if len(crashes) != 1 || crashes[0].Detail != "killed" || s.Stats().Crashes != 1 {
		t.Errorf("crashes: %v", crashes)
	}
	s.Kill(9)
	_ = mustFail(t, s.Run(), FailMisuse)
}

// spyDisks records what the engine tells it. Its disks only complete
// operations.
type spyDisks struct {
	log    []string
	device *Device
	damage bool
}

func (d *spyDisks) Attach(s *Sim) { d.log = append(d.log, fmt.Sprint("attach ", s.Seed())) }
func (d *spyDisks) Mount(dev *Device) Disk {
	d.device = dev
	d.log = append(d.log, fmt.Sprint("mount ", dev.Node(), " ", int64(dev.Now())))
	return noDisk{dev}
}
func (d *spyDisks) Kill(id NodeID) { d.log = append(d.log, fmt.Sprint("kill ", id)) }
func (d *spyDisks) PowerLoss(id NodeID) (string, uint64) {
	d.log = append(d.log, fmt.Sprint("power loss ", id))
	if !d.damage {
		return "", 0
	}
	return "damage", 7
}

func TestDisksFollowTheLifeOfANode(t *testing.T) {
	d := &spyDisks{}
	s, rec := newSim(t, Config{Seed: 3, Disk: func(*rng.Rand) Disks { return d }})
	s.AddNode("a", idle())
	steps := []func(){
		func() { s.Kill(0) }, func() { s.Crash(0) }, func() { s.Crash(0) }, func() { s.Restart(0) },
		func() { s.Kill(0) }, func() { s.Restart(0) }, func() { s.Crash(0) }, func() { s.Crash(0) },
	}
	for i, f := range steps {
		s.At(time.Duration(i+1), "step", f)
	}
	mustPass(t, s.Run())
	want := []string{
		"attach 3", "mount n0 0", "kill n0", "power loss n0", "mount n0 4",
		"kill n0", "mount n0 6", "power loss n0",
	}
	if !slices.Equal(d.log, want) || s.Disks() != Disks(d) {
		t.Errorf("got  %q\nwant %q", d.log, want)
	}
	if n := len(ofKind(rec, trace.KindDiskCrash)); n != 0 {
		t.Errorf("%d reports of damage without damage", n)
	}
	d.damage = true
	s.Restart(0)
	s.At(20, "", func() { s.Crash(0) })
	mustPass(t, s.Run())
	if got := ofKind(rec, trace.KindDiskCrash); len(got) != 1 || got[0].Detail != "damage" || got[0].Digest != 7 || got[0].Node != 0 {
		t.Errorf("damage reported as %v", got)
	}
}

func TestDeviceCompletions(t *testing.T) {
	d := &spyDisks{}
	c := &halfClock{}
	s, rec := newSim(t, Config{Disk: func(*rng.Rand) Disks { return d }, Clock: func(*rng.Rand) Clock { return c }})
	var done []string
	s.AddNode("a", always(&funcNode{}))
	after := func(at, delay time.Duration, tag string) {
		s.Invoke(at, 0, "start", func(ctx Context, _ Node) {
			id := d.device.After(delay, func(ctx Context) {
				if !d.device.Usable("use") {
					t.Error("a completion is not a callback of the node")
				}
				done = append(done, fmt.Sprint(tag, " ", int64(s.Now())))
			})
			if ctx.CancelTimer(TimerID(id)) {
				t.Error("a node cancelled a disk operation")
			}
		})
	}
	after(0, 10, "a") // true time, whatever the clock of the node says
	s.At(5, "speed up", func() { c.switched = 5; s.ClockChanged(0) })
	after(20, 5, "paused")
	s.At(21, "pause", func() { s.Pause(0) })
	s.At(30, "resume", func() { s.Resume(0) })
	after(40, 5, "lost")
	s.At(42, "crash", func() { s.Crash(0); s.Restart(0) })
	after(50, 5, "lost while paused")
	s.At(51, "pause", func() { s.Pause(0) })
	s.At(60, "crash", func() { s.Crash(0); s.Restart(0) })
	after(70, 5, "lost after resuming")
	s.At(71, "pause", func() { s.Pause(0) })
	s.At(80, "resume and crash", func() { s.Resume(0); s.Crash(0) })
	mustPass(t, s.Run())
	if want := []string{"a 10", "paused 30"}; !slices.Equal(done, want) {
		t.Errorf("completed %q, want %q", done, want)
	}
	if s.Pending() != 0 {
		t.Errorf("%d events left", s.Pending())
	}
	// Like timers, they vanish without a trace.
	if drops := ofKind(rec, trace.KindDrop); len(drops) != 0 {
		t.Errorf("dropped %v", drops)
	}
	if d.device.Usable("use") {
		t.Error("the device of a dead node is usable")
	}
	mustPass(t, s.Run())
}
