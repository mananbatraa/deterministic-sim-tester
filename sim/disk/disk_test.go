package disk

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

const ms = time.Millisecond

type quiet struct{}

func (quiet) Start(sim.Context)                            {}
func (quiet) Receive(sim.Context, sim.NodeID, sim.Message) {}
func (quiet) Timer(sim.Context, sim.TimerID, string)       {}
func newQuiet(sim.NodeID) sim.Node                         { return quiet{} }

// rig is a run with one booted node whose disk a test drives by hand.
type rig struct {
	t     testing.TB
	s     *sim.Sim
	disks *Disks
	rec   *trace.Recorder
}

func newRig(t testing.TB, seed uint64, cfg Config) *rig {
	t.Helper()
	f, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := &trace.Recorder{}
	s, err := sim.New(sim.Config{Seed: seed, Disk: f, Trace: rec})
	if err != nil {
		t.Fatal(err)
	}
	ds, ok := Of(s)
	if !ok {
		t.Fatal("Of does not find the disks")
	}
	s.AddNode("n", newQuiet)
	r := &rig{t, s, ds, rec}
	r.settle()
	return r
}

func (r *rig) settle() {
	r.t.Helper()
	if res := r.s.RunFor(0); res.Failure != nil {
		r.t.Fatalf("%v\n%s", res.Failure, res.Failure.Stack)
	}
}

// do runs fn in a callback of the node, now.
func (r *rig) do(fn func(d sim.Disk)) {
	r.t.Helper()
	ran := false
	r.s.Invoke(0, 0, "do", func(ctx sim.Context, _ sim.Node) { ran = true; fn(ctx.Disk()) })
	r.settle()
	if !ran {
		r.t.Fatal("the node is not up")
	}
}

func (r *rig) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) create(name, content string) {
	r.t.Helper()
	r.do(func(d sim.Disk) { r.must(d.Create(name)); r.append(d, name, content) })
}

func (r *rig) append(d sim.Disk, name, content string) {
	r.t.Helper()
	n, err := d.Append(name, []byte(content))
	if err != nil || n != len(content) {
		r.t.Fatalf("append: %d, %v", n, err)
	}
}

// sync syncs files, or the directory for "", and waits for the results.
func (r *rig) sync(names ...string) (errs []error) {
	r.t.Helper()
	r.do(func(d sim.Disk) {
		done := func(_ sim.Context, err error) { errs = append(errs, err) }
		for _, n := range names {
			if n == "" {
				d.SyncDir(done)
			} else {
				d.Sync(n, done)
			}
		}
	})
	r.s.RunFor(time.Hour)
	if len(errs) != len(names) {
		r.t.Fatalf("%d of %d syncs completed", len(errs), len(names))
	}
	return errs
}

func (r *rig) mustSync(names ...string) {
	r.t.Helper()
	for _, err := range r.sync(names...) {
		r.must(err)
	}
}

func (r *rig) powerCycle() {
	r.t.Helper()
	if !r.s.Crash(0) || !r.s.Restart(0) {
		r.t.Fatal("crash and restart failed")
	}
	r.settle()
}

func (r *rig) inject(f Fault) sim.FaultID {
	r.t.Helper()
	f.Everywhere = len(f.Nodes) == 0
	id, err := r.disks.Inject(f)
	r.must(err)
	return id
}

// want checks the content of the whole disk, given as name, content pairs.
func (r *rig) want(when string, pairs ...string) {
	r.t.Helper()
	var got []string
	for _, name := range r.disks.Files(0) {
		b, _ := r.disks.Content(0, name)
		got = append(got, name, string(b))
	}
	if !slices.Equal(got, pairs) {
		r.t.Errorf("%s: disk has %q, want %q", when, got, pairs)
	}
	if n := r.disks.lookup(0); n != nil {
		used := 0
		for _, e := range n.files {
			used += sectorsFor(len(e.file.cache), r.disks.cfg.SectorSize)
		}
		if used != n.used {
			r.t.Errorf("%s: %d sectors in use, counted %d", when, used, n.used)
		}
	}
}

func TestFileOperations(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 4})
	r.do(func(d sim.Disk) {
		r.must(d.Create("b"))
		r.must(d.Create("a"))
		r.append(d, "a", "hello")
		r.append(d, "a", " world")
		if n, err := d.WriteAt("a", []byte("J"), 0); n != 1 || err != nil {
			t.Error(n, err)
		}
		if n, err := d.WriteAt("b", []byte("xy"), 6); n != 2 || err != nil {
			t.Error(n, err)
		}
		if n, err := d.WriteAt("b", nil, 100); n != 0 || err != nil {
			t.Error(n, err)
		}
		if got := d.List(); !slices.Equal(got, []string{"a", "b"}) {
			t.Error(got)
		}
		if n, err := d.Size("a"); n != 11 || err != nil {
			t.Error(n, err)
		}
		buf := make([]byte, 5)
		if n, err := d.ReadAt("a", buf, 6); n != 5 || err != nil || string(buf) != "world" {
			t.Error(n, err, buf)
		}
		if n, err := d.ReadAt("a", buf, 8); n != 3 || !errors.Is(err, io.EOF) || string(buf[:n]) != "rld" {
			t.Error(n, err, buf)
		}
		if n, err := d.ReadAt("a", buf, math.MaxInt64); n != 0 || !errors.Is(err, io.EOF) {
			t.Error(n, err)
		}
		// The caller owns what ReadFile returns.
		b, err := d.ReadFile("a")
		r.must(err)
		b[0] = '?'
	})
	r.want("after writing", "a", "Jello world", "b", "\x00\x00\x00\x00\x00\x00xy")
	r.do(func(d sim.Disk) {
		r.must(d.Truncate("a", 3))
		r.must(d.Truncate("a", 3))
		r.must(d.Truncate("a", 6)) // what was cut off does not come back
		r.must(d.Rename("a", "c"))
		r.must(d.Rename("c", "c"))
	})
	r.want("after truncating", "b", "\x00\x00\x00\x00\x00\x00xy", "c", "Jel\x00\x00\x00")
	r.do(func(d sim.Disk) { r.must(d.Rename("c", "b")) })
	r.want("after replacing", "b", "Jel\x00\x00\x00")
	r.do(func(d sim.Disk) { r.must(d.Remove("b")) })
	r.want("at the end")
}

func TestErrors(t *testing.T) {
	r := newRig(t, 1, Config{})
	r.create("f", "x")
	r.do(func(d sim.Disk) {
		_, readErr := d.ReadFile("no")
		_, sizeErr := d.Size("no")
		_, appendErr := d.Append("no", []byte("x"))
		_, negWrite := d.WriteAt("f", []byte("x"), -1)
		_, negRead := d.ReadAt("f", nil, -1)
		for i, tt := range []struct{ got, want error }{
			{readErr, ErrNotExist}, {sizeErr, ErrNotExist}, {appendErr, ErrNotExist},
			{d.Remove("no"), ErrNotExist}, {d.Rename("no", "f"), ErrNotExist}, {d.Truncate("no", 0), ErrNotExist},
			{d.Create("f"), ErrExist}, {d.Create(""), ErrInvalid}, {d.Rename("f", ""), ErrInvalid},
			{negWrite, ErrInvalid}, {negRead, ErrInvalid}, {d.Truncate("f", -1), ErrInvalid},
			{d.Truncate("f", math.MaxInt64), ErrNoSpace},
		} {
			var pe *fs.PathError
			if !errors.Is(tt.got, tt.want) || !errors.As(tt.got, &pe) {
				t.Errorf("%d: %v, want %v", i, tt.got, tt.want)
			}
		}
	})
	r.want("afterwards", "f", "x")
	if errs := r.sync("no"); !errors.Is(errs[0], ErrNotExist) {
		t.Errorf("sync of a missing file: %v", errs[0])
	}
}

func TestSyncedDataSurvivesAndTheRestDoesNot(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 4, Crash: CrashLoseAll})
	r.create("a", "durable")
	r.create("gone", "name never synced")
	r.do(func(d sim.Disk) { d.Remove("gone") })
	r.mustSync("a", "")
	r.create("late", "content synced, name not")
	r.mustSync("late")
	r.do(func(d sim.Disk) { r.append(d, "a", " and more"); d.WriteAt("a", []byte("D"), 0) })
	r.want("before", "a", "Durable and more", "late", "content synced, name not")
	r.powerCycle()
	r.want("after", "a", "durable")
	if st := r.disks.Stats(0); st.UnsafeCrashes != 1 || st.TornCrashes != 0 || st.Syncs != 3 {
		t.Errorf("stats %+v", st)
	}
	r.powerCycle()
	if st := r.disks.Stats(0); st.UnsafeCrashes != 1 {
		t.Error("a crash of a clean disk counts as unsafe")
	}
}

func TestUnsyncedChangesOfNames(t *testing.T) {
	for _, tt := range []struct {
		policy CrashPolicy
		want   []string
	}{
		{CrashLoseAll, []string{"a", "1", "b", "2", "c", "3"}},
		{CrashKeepAll, []string{"b", "1"}},
	} {
		r := newRig(t, 1, Config{Crash: tt.policy})
		r.create("a", "1")
		r.create("b", "2")
		r.create("c", "3")
		r.mustSync("a", "b", "c", "")
		r.do(func(d sim.Disk) { r.must(d.Rename("a", "b")); r.must(d.Remove("c")) })
		r.powerCycle()
		r.want(fmt.Sprint("policy ", tt.policy), tt.want...)
	}
}

func TestKillKeepsThePageCache(t *testing.T) {
	r := newRig(t, 1, Config{Crash: CrashLoseAll})
	r.create("a", "unsynced")
	r.s.Kill(0)
	r.want("while dead", "a", "unsynced")
	r.s.Restart(0)
	r.settle()
	r.want("after kill", "a", "unsynced")
	r.s.Kill(0)
	if !r.s.Crash(0) {
		t.Error("power failure of a killed node had no effect")
	}
	r.want("after the power failure")
	if r.s.Crash(0) || r.s.Kill(0) {
		t.Error("the node died three times")
	}
}

// A sync covers what was written before it was called, not what was written
// while it ran.
func TestSyncCoversOnlyEarlierWrites(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 4, Crash: CrashLoseAll, SyncLatency: Latency{Base: 10 * ms}})
	r.create("a", "one.")
	r.mustSync("")
	r.do(func(d sim.Disk) {
		r.append(d, "a", "two.")
		d.Sync("a", nil)
		r.append(d, "a", "three")
		d.WriteAt("a", []byte("ONE!"), 0)
		d.Create("b")
	})
	r.s.RunFor(10*ms - 1)
	if b, _ := r.disks.Durable(0, "a"); len(b) != 0 {
		t.Errorf("durable too early: %q", b)
	}
	r.s.RunFor(1)
	if b, _ := r.disks.Durable(0, "a"); string(b) != "one.two." {
		t.Errorf("durable: %q", b)
	}
	r.powerCycle()
	r.want("after the crash", "a", "one.two.")
}

func TestSyncDirCoversOnlyEarlierChanges(t *testing.T) {
	r := newRig(t, 1, Config{Crash: CrashLoseAll, SyncLatency: Latency{Base: ms}})
	r.do(func(d sim.Disk) {
		d.Create("a")
		d.SyncDir(nil)
		d.Rename("a", "b")
		d.Create("c")
	})
	r.s.RunFor(ms)
	r.powerCycle()
	r.want("after", "a", "")
}

func TestCrashDuringSync(t *testing.T) {
	r := newRig(t, 1, Config{Crash: CrashLoseAll, SyncLatency: Latency{Base: 10 * ms}})
	r.create("a", "x")
	r.do(func(d sim.Disk) {
		done := func(sim.Context, error) { t.Error("the sync completed") }
		d.Sync("a", done)
		d.SyncDir(done)
	})
	r.s.RunFor(5 * ms)
	r.powerCycle()
	r.s.RunFor(time.Second)
	r.want("after")
	if r.s.Pending() != 0 {
		t.Error("the completion lingers")
	}
}

func TestSyncWaitsWhileTheNodeIsPaused(t *testing.T) {
	r := newRig(t, 1, Config{SyncLatency: Latency{Base: 10 * ms}})
	r.create("a", "x")
	var at []time.Duration
	r.do(func(d sim.Disk) { d.Sync("a", func(sim.Context, error) { at = append(at, r.s.Now()) }) })
	r.s.Pause(0)
	r.s.RunFor(50 * ms)
	r.s.Resume(0)
	r.settle()
	if !slices.Equal(at, []time.Duration{50 * ms}) {
		t.Errorf("completed at %v", at)
	}
}

func TestSyncTimes(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 100, Bandwidth: 10_000, SyncLatency: Latency{Base: ms}})
	r.create("a", strings.Repeat("x", 150))
	var at []time.Duration
	sync := func(d sim.Disk) { d.Sync("a", func(sim.Context, error) { at = append(at, r.s.Now()) }) }
	r.do(func(d sim.Disk) { sync(d); sync(d); d.SyncDir(func(sim.Context, error) { at = append(at, r.s.Now()) }) })
	r.s.RunFor(time.Second)
	// Two sectors take 20 ms, and the second sync cannot know that the first
	// will have written them. The directory counts as one sector.
	if want := []time.Duration{21 * ms, 42 * ms, 53 * ms}; !slices.Equal(at, want) {
		t.Errorf("completed at %v, want %v", at, want)
	}
	at = nil
	r.inject(Fault{Delay: 5 * ms, Bandwidth: 5_000})
	slower := r.inject(Fault{Delay: ms, Bandwidth: 8_000})
	r.do(func(d sim.Disk) { d.WriteAt("a", []byte("y"), 0); sync(d) })
	start := r.s.Now()
	r.disks.Clear(slower) // too late for the sync in progress
	r.s.RunFor(time.Second)
	if want := []time.Duration{start + 27*ms}; !slices.Equal(at, want) {
		t.Errorf("completed at %v, want %v", at, want)
	}
}

func TestDiskFull(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 4, Capacity: 16})
	r.create("a", "12345") // two sectors
	r.create("b", "1")
	r.do(func(d sim.Disk) {
		n, err := d.Append("a", []byte("6789abcdef"))
		if n != 7 || !errors.Is(err, ErrNoSpace) {
			t.Errorf("wrote %d, %v", n, err)
		}
		if n, err := d.Append("a", []byte("x")); n != 0 || !errors.Is(err, ErrNoSpace) {
			t.Errorf("wrote %d, %v", n, err)
		}
		if n, err := d.WriteAt("b", []byte("x"), math.MaxInt64); n != 0 || !errors.Is(err, ErrNoSpace) {
			t.Errorf("wrote %d, %v", n, err)
		}
		r.append(d, "b", "234") // fits into its sector
		if err := d.Truncate("b", 5); !errors.Is(err, ErrNoSpace) {
			t.Error(err)
		}
	})
	r.want("full", "a", "123456789abc", "b", "1234")
	r.do(func(d sim.Disk) { r.must(d.Remove("a")); r.append(d, "b", "56789abcdefg") })
	r.want("after making room", "b", "123456789abcdefg"[:4]+"56789abcdefg")

	r = newRig(t, 1, Config{SectorSize: 4})
	r.create("a", "12345")
	id := r.inject(Fault{Full: true})
	r.do(func(d sim.Disk) {
		if n, err := d.Append("a", []byte("6789")); n != 3 || !errors.Is(err, ErrNoSpace) {
			t.Errorf("wrote %d, %v", n, err)
		}
		if n, err := d.WriteAt("a", []byte("xx"), 0); n != 2 || err != nil {
			t.Errorf("overwriting failed: %d, %v", n, err)
		}
	})
	r.disks.Clear(id)
	r.do(func(d sim.Disk) { r.append(d, "a", "9") })
	r.want("after the fault", "a", "xx3456789")
	if st := r.disks.Stats(0); st.NoSpace != 1 {
		t.Errorf("stats %+v", st)
	}
}

func TestInjectedErrors(t *testing.T) {
	r := newRig(t, 1, Config{})
	r.create("a", "x")
	w := r.inject(Fault{WriteError: 1})
	r.do(func(d sim.Disk) {
		_, werr := d.WriteAt("a", []byte("y"), 0)
		_, aerr := d.Append("a", []byte("y"))
		for i, err := range []error{werr, aerr, d.Create("b"), d.Rename("a", "b"), d.Remove("a"), d.Truncate("a", 0)} {
			if !errors.Is(err, ErrIO) {
				t.Errorf("%d: %v", i, err)
			}
		}
		if b, err := d.ReadFile("a"); string(b) != "x" || err != nil {
			t.Errorf("read %q, %v", b, err)
		}
	})
	r.disks.Clear(w)
	r.inject(Fault{ReadError: 1})
	r.do(func(d sim.Disk) {
		_, err := d.ReadFile("a")
		n, aerr := d.ReadAt("a", make([]byte, 1), 0)
		if !errors.Is(err, ErrIO) || !errors.Is(aerr, ErrIO) || n != 0 {
			t.Errorf("%v, %d, %v", err, n, aerr)
		}
		r.append(d, "a", "y")
	})
	if r.disks.Heal() != 1 || len(r.disks.ActiveFaults()) != 0 {
		t.Error("Heal left something")
	}
	r.want("afterwards", "a", "xy")
	if st := r.disks.Stats(0); st.WriteErrors != 6 || st.ReadErrors != 2 {
		t.Errorf("stats %+v", st)
	}
}

// After a failed sync the data is readable but will never be durable, and the
// next sync says that all is well.
func TestFailedSyncLosesData(t *testing.T) {
	lost, torn := 0, 0
	for seed := range uint64(60) {
		r := newRig(t, seed, Config{SectorSize: 4, Crash: CrashKeepAll})
		r.create("a", "oldoldol")
		r.mustSync("a", "")
		r.do(func(d sim.Disk) { d.WriteAt("a", []byte("newnewne"), 0) })
		id := r.inject(Fault{SyncError: 1})
		if errs := r.sync("a"); !errors.Is(errs[0], ErrIO) {
			t.Fatalf("sync: %v", errs[0])
		}
		r.disks.Clear(id)
		r.want("after the failure", "a", "newnewne")
		r.mustSync("a")
		r.powerCycle()
		b, _ := r.disks.Content(0, "a")
		switch string(b) {
		case "oldoldol":
			lost++
		case "newnldol", "oldoewne":
			torn++
		case "newnewne":
		default:
			t.Fatalf("seed %d: %q", seed, b)
		}
	}
	if lost == 0 || torn == 0 {
		t.Errorf("lost %d, torn %d", lost, torn)
	}
}

// Writing to a sector again after a failed sync saves the whole sector.
func TestRewriteAfterFailedSync(t *testing.T) {
	for seed := range uint64(20) {
		r := newRig(t, seed, Config{SectorSize: 4, Crash: CrashLoseAll})
		r.create("a", "....")
		r.mustSync("a", "")
		r.do(func(d sim.Disk) { d.WriteAt("a", []byte("AB"), 0) })
		id := r.inject(Fault{SyncError: 1})
		r.sync("a")
		r.disks.Clear(id)
		r.do(func(d sim.Disk) { d.WriteAt("a", []byte("C"), 2) })
		r.mustSync("a")
		r.powerCycle()
		r.want("after", "a", "ABC.")
	}
}

func TestFailedDirectorySyncCanBeRepeated(t *testing.T) {
	r := newRig(t, 1, Config{Crash: CrashLoseAll})
	r.create("a", "x")
	r.mustSync("a")
	id := r.inject(Fault{SyncError: 1})
	if errs := r.sync(""); !errors.Is(errs[0], ErrIO) {
		t.Fatal(errs[0])
	}
	r.disks.Clear(id)
	r.mustSync("")
	r.powerCycle()
	r.want("after", "a", "x")
}

func TestIgnoredSync(t *testing.T) {
	r := newRig(t, 1, Config{Crash: CrashLoseAll})
	r.create("a", "x")
	r.mustSync("a", "")
	id := r.inject(Fault{IgnoreSync: 1})
	r.do(func(d sim.Disk) { r.append(d, "a", "y") })
	r.mustSync("a")
	if b, _ := r.disks.Durable(0, "a"); string(b) != "x" {
		t.Errorf("durable %q", b)
	}
	r.disks.Clear(id)
	r.mustSync("a")
	if b, _ := r.disks.Durable(0, "a"); string(b) != "xy" {
		t.Errorf("an honest sync did not save the data: %q", b)
	}
	if st := r.disks.Stats(0); st.IgnoredSyncs != 1 {
		t.Errorf("stats %+v", st)
	}
}

// differingBits counts the bits in which two strings of equal length differ.
func differingBits(t *testing.T, a, b string) int {
	t.Helper()
	if len(a) != len(b) {
		t.Fatalf("lengths %d and %d", len(a), len(b))
	}
	n := 0
	for i := range len(a) {
		for x := a[i] ^ b[i]; x != 0; x &= x - 1 {
			n++
		}
	}
	return n
}

func TestCorruptionIsHiddenUntilTheCrash(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 4})
	r.inject(Fault{Corrupt: 1})
	const content = "0123456789" // three sectors
	r.create("a", content)
	r.mustSync("a", "")
	r.want("before", "a", content)
	r.powerCycle()
	b, _ := r.disks.Content(0, "a")
	if n := differingBits(t, content, string(b)); n != 3 {
		t.Errorf("%d bits flipped in %q", n, b)
	}
	if st := r.disks.Stats(0); st.FlippedBits != 3 {
		t.Errorf("stats %+v", st)
	}
}

func TestFlipBits(t *testing.T) {
	r := newRig(t, 3, Config{SectorSize: 4})
	content := strings.Repeat("x", 64)
	r.create("a", content)
	if err := r.disks.FlipBits(0, "a", 1); !errors.Is(err, ErrNotExist) {
		t.Errorf("flipped a file that is not durable: %v", err)
	}
	r.mustSync("")
	if err := r.disks.FlipBits(0, "a", 1); err == nil {
		t.Error("flipped a bit of an empty file")
	}
	r.mustSync("a")
	if err := r.disks.FlipBits(0, "a", 0); err == nil {
		t.Error("flipped no bits")
	}
	if err := r.disks.FlipBits(7, "a", 1); err == nil {
		t.Error("flipped a bit of an unknown node")
	}
	r.must(r.disks.FlipBits(0, "a", 1))
	b, _ := r.disks.Content(0, "a")
	saved, _ := r.disks.Durable(0, "a")
	if differingBits(t, content, string(b)) != 1 || string(saved) != string(b) {
		t.Errorf("cache %q, disk %q", b, saved)
	}
	// Dirty sectors hide the damage, and a sync repairs it.
	r.do(func(d sim.Disk) { d.WriteAt("a", []byte(content), 0) })
	r.must(r.disks.FlipBits(0, "a", 1))
	r.want("dirty", "a", content)
	r.mustSync("a")
	if saved, _ := r.disks.Durable(0, "a"); string(saved) != content {
		t.Errorf("disk %q", saved)
	}
}

func TestFlipBitsPicksAFile(t *testing.T) {
	hit := map[string]int{}
	for seed := range uint64(60) {
		r := newRig(t, seed, Config{})
		if err := r.disks.FlipBits(0, "", 1); !errors.Is(err, ErrNotExist) {
			t.Fatalf("empty disk: %v", err)
		}
		r.create("empty", "")
		r.create("a", "aaaa")
		r.create("b", "bbbb")
		r.create("unsynced", "cccc")
		r.mustSync("")
		r.mustSync("empty")
		if err := r.disks.FlipBits(0, "", 1); !errors.Is(err, ErrNotExist) {
			t.Fatalf("no durable content: %v", err)
		}
		r.mustSync("a")
		r.mustSync("b")
		r.must(r.disks.FlipBits(0, "", 1))
		for name, content := range map[string]string{"empty": "", "a": "aaaa", "b": "bbbb", "unsynced": "cccc"} {
			b, _ := r.disks.Content(0, name)
			hit[name] += differingBits(t, content, string(b))
		}
	}
	if hit["a"] < 15 || hit["b"] < 15 || hit["a"]+hit["b"] != 60 {
		t.Errorf("flips per file: %v", hit)
	}
}

// Every outcome that the rules allow must come up, and no other.
func TestCrashOutcomes(t *testing.T) {
	for _, tt := range []struct {
		name  string
		setup string
		ops   func(d sim.Disk)
		want  []string
	}{
		{"torn write", "aabb", func(d sim.Disk) { d.WriteAt("f", []byte("AABB"), 0) },
			[]string{"AABB", "AAbb", "aaBB", "aabb"}},
		{"two writes to a sector", "aa", func(d sim.Disk) {
			d.WriteAt("f", []byte("b"), 0)
			d.WriteAt("f", []byte("c"), 1)
		}, []string{"aa", "ba", "bc"}},
		{"append", "a", func(d sim.Disk) { d.Append("f", []byte("bcc")) },
			[]string{"a", "a\x00\x00\x00", "a\x00cc", "ab\x00\x00", "abcc"}},
		{"shrink", "aabb", func(d sim.Disk) { d.Truncate("f", 1) }, []string{"a", "aabb"}},
		{"shrink and grow", "aabb", func(d sim.Disk) { d.Truncate("f", 1); d.Truncate("f", 4) },
			[]string{"a", "a\x00\x00\x00", "aabb"}},
		{"shrink and rewrite", "aabb", func(d sim.Disk) { d.Truncate("f", 0); d.Append("f", []byte("XX")) },
			[]string{"", "XX", "\x00\x00", "aabb"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			seen := map[string]bool{}
			for seed := range uint64(400) {
				r := newRig(t, seed, Config{SectorSize: 2})
				r.create("f", tt.setup)
				r.mustSync("f", "")
				r.do(tt.ops)
				r.powerCycle()
				b, _ := r.disks.Content(0, "f")
				seen[string(b)] = true
			}
			var got []string
			for s := range seen {
				got = append(got, s)
			}
			slices.Sort(got)
			slices.Sort(tt.want)
			if !slices.Equal(got, tt.want) {
				t.Errorf("got  %q\nwant %q", got, tt.want)
			}
		})
	}
}

func TestDirectoryChangesSurviveInOrder(t *testing.T) {
	seen := map[string]bool{}
	for seed := range uint64(200) {
		r := newRig(t, seed, Config{})
		r.do(func(d sim.Disk) { d.Create("a"); d.Create("b"); d.Rename("a", "c"); d.Remove("b") })
		r.powerCycle()
		seen[strings.Join(r.disks.Files(0), "")] = true
	}
	for _, want := range []string{"", "a", "ab", "bc", "c"} {
		if !seen[want] {
			t.Errorf("never saw %q", want)
		}
	}
	if len(seen) != 5 {
		t.Errorf("saw %v", seen)
	}
}

// Rewriting the same data forever without a sync must not use ever more
// memory, and must not cost correctness.
func TestVersionsAreBounded(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 4, Crash: CrashKeepAll})
	r.create("a", "")
	r.do(func(d sim.Disk) {
		for i := range 1000 {
			d.WriteAt("a", fmt.Appendf(nil, "%04d", i), 0)
			d.Append("a", []byte("x"))
		}
	})
	f := r.disks.lookup(0).files.lookup("a")
	if n := len(f.dirty[0].versions); n > defaultMaxVersions {
		t.Errorf("%d versions of a sector", n)
	}
	if n := len(f.resizes); n > defaultMaxVersions {
		t.Errorf("%d versions of the size", n)
	}
	want, _ := r.disks.Content(0, "a")
	r.powerCycle()
	r.want("after", "a", string(want))
}

// The state that a sync in progress will save must not be forgotten.
func TestManyWritesDuringASync(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 4, Crash: CrashLoseAll, SyncLatency: Latency{Base: ms}})
	r.create("a", "1")
	r.mustSync("")
	r.do(func(d sim.Disk) {
		d.Append("a", []byte("2"))
		d.Sync("a", nil)
		for range 100 {
			d.WriteAt("a", []byte("x"), 0)
			d.Append("a", []byte("x"))
		}
	})
	r.s.RunFor(ms)
	r.powerCycle()
	r.want("after", "a", "12")
}

// A crash also ends what the disk was busy with.
func TestCrashFreesTheDisk(t *testing.T) {
	for _, stop := range []string{"crash", "kill"} {
		r := newRig(t, 1, Config{SyncLatency: Latency{Base: time.Second}})
		r.create("a", "x")
		r.do(func(d sim.Disk) { d.SyncDir(nil); d.Sync("a", nil); d.Sync("a", nil) })
		if stop == "crash" {
			r.powerCycle()
		} else {
			r.s.Kill(0)
			r.s.Restart(0)
			r.settle()
		}
		n := r.disks.lookup(0)
		if n.inFlight != 0 {
			t.Errorf("%s: %d syncs in progress", stop, n.inFlight)
		}
		if free := r.disks.BusyUntil(0) <= r.s.Now(); free != (stop == "crash") {
			t.Errorf("%s: the disk is busy until %v", stop, r.disks.BusyUntil(0))
		}
		if got := r.disks.BusyUntil(7); got != 0 {
			t.Errorf("a disk that nobody has used is busy until %v", got)
		}
	}
}

// Every crash and every failed sync has luck of its own.
func TestDamageVariesWithinARun(t *testing.T) {
	crashes, failures := map[string]bool{}, map[string]bool{}
	r := newRig(t, 1, Config{SectorSize: 1})
	r.create("a", "........")
	r.mustSync("a", "")
	for range 20 {
		r.do(func(d sim.Disk) { d.WriteAt("a", []byte("........"), 0) })
		r.mustSync("a")
		r.do(func(d sim.Disk) { d.WriteAt("a", []byte("abcdefgh"), 0) })
		r.powerCycle()
		b, _ := r.disks.Durable(0, "a")
		crashes[string(b)] = true

		r.do(func(d sim.Disk) { d.WriteAt("a", []byte("........"), 0) })
		r.mustSync("a")
		r.do(func(d sim.Disk) { d.WriteAt("a", []byte("abcdefgh"), 0) })
		id := r.inject(Fault{SyncError: 1})
		r.sync("a")
		r.disks.Clear(id)
		b, _ = r.disks.Durable(0, "a")
		failures[string(b)] = true
	}
	if len(crashes) < 5 || len(failures) < 5 {
		t.Errorf("20 crashes left %d states and 20 failed syncs %d", len(crashes), len(failures))
	}
}

func TestCorruptionChance(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 1})
	r.inject(Fault{Corrupt: 0.25})
	r.create("a", strings.Repeat("x", 4000))
	r.mustSync("a")
	if n := r.disks.Stats(0).FlippedBits; n < 900 || n > 1100 {
		t.Errorf("%d of 4000 sectors are corrupt, want about 1000", n)
	}
}

func TestOperationsAreTraced(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 4, Crash: CrashLoseAll, SyncLatency: Latency{Base: ms}})
	skip := len(r.rec.Events)
	r.create("a", "hello")
	r.sync("a", "no")
	r.do(func(d sim.Disk) { d.Create("a"); d.Remove("a") })
	r.powerCycle()
	var got []string
	refs := map[uint64]int{}
	for _, e := range r.rec.Events[skip:] {
		switch e.Kind {
		case trace.KindDisk, trace.KindDiskDone, trace.KindDiskCrash:
			got = append(got, fmt.Sprintf("%v %q %s", e.Kind, e.Name, e.Detail))
			if e.Ref != 0 {
				refs[e.Ref]++
			}
		}
	}
	want := []string{
		`disk "a" create`,
		`disk "a" append 5 bytes at 0`,
		`disk "a" sync: 2 sectors`,
		`disk "no" sync: 0 sectors`,
		`disk-done "no" sync: file does not exist`,
		`disk-done "a" sync: ok`,
		`disk "a" create: file already exists`,
		`disk "a" remove`,
		`disk-crash "" kept 0 of 2 directory changes and 0 of 0 unsynced sectors`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	for ref, n := range refs {
		if n != 2 {
			t.Errorf("operation %d has %d events", ref, n)
		}
	}
	if len(refs) != 2 {
		t.Errorf("%d syncs in the trace", len(refs))
	}
}

func TestCrashInTheMiddleOfACallback(t *testing.T) {
	r := newRig(t, 1, Config{Crash: CrashKeepAll})
	r.do(func(d sim.Disk) {
		r.must(d.Create("a"))
		r.s.Crash(0)
		_, rerr := d.ReadFile("a")
		_, serr := d.Size("a")
		_, werr := d.Append("a", []byte("x"))
		for i, err := range []error{d.Create("b"), d.Remove("a"), d.Truncate("a", 1), rerr, serr, werr} {
			if !errors.Is(err, sim.ErrCrashed) {
				t.Errorf("%d: %v", i, err)
			}
		}
		if d.List() != nil {
			t.Error("List works")
		}
		d.Sync("a", nil)
		d.SyncDir(nil)
	})
	r.want("after", "a", "")
	if r.s.Pending() != 0 {
		t.Error("a dead node started a sync")
	}
}

func TestDisksAreSeparate(t *testing.T) {
	r := newRig(t, 1, Config{})
	r.s.AddNode("m", newQuiet)
	r.settle()
	r.create("a", "x")
	if _, ok := r.disks.Content(1, "a"); ok || len(r.disks.Files(1)) != 0 {
		t.Error("node 1 sees the file of node 0")
	}
	r.inject(Fault{Nodes: []sim.NodeID{1}, WriteError: 1})
	r.do(func(d sim.Disk) { r.must(d.Create("b")) })
	r.s.Invoke(0, 1, "", func(ctx sim.Context, _ sim.Node) {
		if err := ctx.Disk().Create("b"); !errors.Is(err, ErrIO) {
			t.Errorf("node 1: %v", err)
		}
	})
	r.settle()
	if r.disks.Files(9) != nil || r.disks.Stats(-1) != (Stats{}) {
		t.Error("unknown nodes have disks")
	}
	if _, ok := r.disks.Durable(9, "a"); ok {
		t.Error("unknown nodes have files")
	}
}

func TestFaultsCombineAndAreTraced(t *testing.T) {
	r := newRig(t, 1, Config{Bandwidth: 100})
	a := r.inject(Fault{Name: "x", Nodes: []sim.NodeID{0, 0}, WriteError: 0.5, SyncError: 0.5, ReadError: 0.5, IgnoreSync: 0.5, Corrupt: 0.5, Delay: math.MaxInt64, Bandwidth: 200})
	b := r.inject(Fault{WriteError: 0.5, SyncError: 0.5, ReadError: 0.5, IgnoreSync: 0.5, Corrupt: 0.5, Delay: 5, Bandwidth: 50, Full: true})
	c := r.disks.condition(0)
	if fmt.Sprint(c) != fmt.Sprint(Fault{Full: true, WriteError: 0.75, SyncError: 0.75, ReadError: 0.75, IgnoreSync: 0.75, Corrupt: 0.75, Delay: math.MaxInt64, Bandwidth: 50}) {
		t.Errorf("condition %v", c)
	}
	if got := r.disks.ActiveFaults(); !slices.Equal(got, []sim.FaultID{a, b}) {
		t.Errorf("active %v", got)
	}
	if !r.disks.Clear(a) || r.disks.Clear(a) || !r.disks.Clear(b) {
		t.Error("Clear is wrong")
	}
	if c := r.disks.condition(0); c.String() != "bandwidth 100 B/s: " {
		t.Errorf("condition %v", c)
	}
	last := r.rec.Events[len(r.rec.Events)-3]
	if last.Kind != trace.KindFaultStart || last.Name != "disk fault" ||
		last.Detail != "full, write errors 0.5, read errors 0.5, sync errors 0.5, ignored syncs 0.5, corruption 0.5, delay 5ns, bandwidth 50 B/s: all nodes" {
		t.Errorf("traced %v", last)
	}
}

func TestValidation(t *testing.T) {
	for want, cfg := range map[string]Config{
		"SectorSize is -1":         {SectorSize: -1},
		"SectorSize is 1048577":    {SectorSize: maxSectorSize + 1},
		"Capacity is -1":           {Capacity: -1},
		"Capacity is 1073741825":   {Capacity: maxCapacity + 1},
		"Bandwidth is negative":    {Bandwidth: -1},
		"unknown Crash policy 3":   {Crash: 3},
		"Latency.Base is negative": {SyncLatency: Latency{Base: -1}},
	} {
		if _, err := New(cfg); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("New(%+v): %v, want %q", cfg, err, want)
		}
	}
	for _, cfg := range []Config{{}, SSD(), HDD()} {
		if _, err := New(cfg); err != nil {
			t.Error(err)
		}
	}
	r := newRig(t, 1, Config{})
	for want, f := range map[string]Fault{
		"no nodes given":        {Full: true},
		"both Nodes and":        {Full: true, Everywhere: true, Nodes: []sim.NodeID{0}},
		"unknown node n1":       {Full: true, Nodes: []sim.NodeID{1}},
		"unknown node n-1":      {Full: true, Nodes: []sim.NodeID{-1}},
		"no effect":             {Everywhere: true},
		"WriteError is 2":       {Everywhere: true, WriteError: 2},
		"ReadError is NaN":      {Everywhere: true, ReadError: math.NaN()},
		"SyncError is -1":       {Everywhere: true, SyncError: -1},
		"IgnoreSync is 2":       {Everywhere: true, IgnoreSync: 2},
		"Corrupt is 2":          {Everywhere: true, Corrupt: 2},
		"Delay is negative":     {Everywhere: true, Delay: -1},
		"Bandwidth is negative": {Everywhere: true, Bandwidth: -1},
	} {
		if _, err := r.disks.Inject(f); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Inject(%+v): %v, want %q", f, err, want)
		}
	}
	if r.s.ActiveFaults() != 0 {
		t.Error("a rejected fault was started")
	}
	plain, err := sim.New(sim.Config{})
	r.must(err)
	if _, ok := Of(plain); ok {
		t.Error("Of found disks in a run without them")
	}
}

func TestReplace(t *testing.T) {
	seen := map[string]bool{}
	for seed := range uint64(300) {
		r := newRig(t, seed, Config{SectorSize: 2, SyncLatency: Latency{Base: 10 * ms}})
		r.create("f", "old!")
		r.mustSync("f", "")
		replaced := false
		start := r.s.Now()
		r.s.Invoke(0, 0, "", func(ctx sim.Context, _ sim.Node) {
			r.must(Replace(ctx, "f", []byte("brand new"), func(_ sim.Context, err error) { r.must(err); replaced = true }))
		})
		r.s.RunUntil(start + time.Duration(seed%25)*ms)
		if replaced != (seed%25 >= 20) {
			t.Fatalf("after %d ms: replaced = %v", seed%25, replaced)
		}
		r.powerCycle()
		b, _ := r.disks.Content(0, "f")
		if string(b) != "brand new" && (replaced || string(b) != "old!") {
			t.Fatalf("seed %d: %q after replaced = %v", seed, b, replaced)
		}
		seen[fmt.Sprint(string(b), len(r.disks.Files(0)))] = true

		// A leftover temporary file is no obstacle.
		r.s.Invoke(0, 0, "", func(ctx sim.Context, _ sim.Node) { r.must(Replace(ctx, "f", []byte("3"), nil)) })
		r.s.RunFor(time.Second)
		r.want("in the end", "f", "3")
	}
	if len(seen) != 3 { // old with and without a temporary file, new
		t.Errorf("saw %v", seen)
	}
}

func TestReplaceReportsErrors(t *testing.T) {
	r := newRig(t, 1, Config{SectorSize: 4, Capacity: 8})
	r.create("f", "old")
	replace := func(data string) (now, later error) {
		r.s.Invoke(0, 0, "", func(ctx sim.Context, _ sim.Node) {
			now = Replace(ctx, "f", []byte(data), func(_ sim.Context, err error) { later = err })
		})
		r.s.RunFor(time.Second)
		return now, later
	}
	if now, later := replace("too long"); !errors.Is(now, ErrNoSpace) || later != nil {
		t.Error(now, later)
	}
	id := r.inject(Fault{SyncError: 1})
	if now, later := replace("new"); now != nil || !errors.Is(later, ErrIO) {
		t.Error(now, later)
	}
	r.disks.Clear(id)
	r.inject(Fault{WriteError: 1})
	if now, later := replace("new"); !errors.Is(now, ErrIO) || later != nil {
		t.Error(now, later)
	}
	if b, _ := r.disks.Content(0, "f"); string(b) != "old" {
		t.Errorf("content %q", b)
	}
}
