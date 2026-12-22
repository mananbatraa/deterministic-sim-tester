package disk

import (
	"bytes"
	"errors"
	"fmt"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// The audit drives a disk with random operations next to a naive model. The
// model remembers every state that each file and the directory ever had, and
// which of them the completed syncs guarantee. It shares no code with the
// package.

const auditSector = 4

// oracleFile is the history of one file, whatever it is called.
type oracleFile struct {
	states []oracleState // the last one is the current content
	base   int           // states before this one can no longer come back
	// broken is set by a failed sync: from then on any mixture of the states
	// since base is possible. The sync may also have left the file short, in
	// the middle of a sector, and a later one grown it again with zeros.
	broken bool
}

type oracleState struct {
	data []byte
	// epoch counts how often the file was cut off so far. A crash never mixes
	// states from before and after a cut.
	epoch int
}

func (f *oracleFile) now() []byte { return f.states[len(f.states)-1].data }

func (f *oracleFile) set(data []byte) {
	last := f.states[len(f.states)-1]
	epoch := last.epoch
	if len(data) < len(last.data) {
		epoch++
	}
	f.states = append(f.states, oracleState{data, epoch})
}

func sectorOf(data []byte, i, size int) []byte {
	out := make([]byte, auditSector)
	if start := i * auditSector; start < len(data) {
		copy(out, data[start:])
	}
	// Nothing is visible beyond the end of the recovered file.
	return out[:min(auditSector, size-i*auditSector)]
}

// allows reports whether got may be what a power failure left of the file.
func (f *oracleFile) allows(got []byte) bool {
	possible := f.states[f.base:]
	for _, size := range possible {
		if len(size.data) != len(got) {
			continue
		}
		ok := true
		for i := 0; i*auditSector < len(got) && ok; i++ {
			ok = slices.ContainsFunc(possible, func(s oracleState) bool {
				want, have := sectorOf(s.data, i, len(got)), sectorOf(got, i, len(got))
				if f.broken {
					n := len(bytes.TrimRight(have, "\x00"))
					return bytes.HasPrefix(want, have[:n])
				}
				return s.epoch == size.epoch && bytes.Equal(want, have)
			})
		}
		if ok {
			return true
		}
	}
	return false
}

type oracle struct {
	files map[string]*oracleFile
	dirs  []map[string]*oracleFile // every state of the directory; the last is current
	base  int
}

func newOracle() *oracle {
	o := &oracle{files: map[string]*oracleFile{}}
	o.dirs = append(o.dirs, map[string]*oracleFile{})
	return o
}

func (o *oracle) snapshot() {
	c := map[string]*oracleFile{}
	for name, f := range o.files {
		c[name] = f
	}
	o.dirs = append(o.dirs, c)
}

func (o *oracle) names() []string {
	var names []string
	for n := range o.files {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// recover checks what a crash left against everything that was possible, and
// continues from there.
func (o *oracle) recover(ds *Disks) error {
	got := map[string][]byte{}
	for _, name := range ds.Files(0) {
		got[name], _ = ds.Content(0, name)
	}
	for _, dir := range o.dirs[o.base:] {
		ok := len(dir) == len(got)
		for name, f := range dir {
			b, exists := got[name]
			ok = ok && exists && f.allows(b)
		}
		if ok {
			o.files = map[string]*oracleFile{}
			for name, b := range got {
				o.files[name] = &oracleFile{states: []oracleState{{data: b}}}
			}
			o.dirs, o.base = nil, 0
			o.snapshot()
			return nil
		}
	}
	return fmt.Errorf("the crash left %q, which no sequence of events explains", got)
}

// same checks that the node sees exactly the current state.
func (o *oracle) same(ds *Disks) error {
	if got, want := ds.Files(0), o.names(); !slices.Equal(got, want) {
		return fmt.Errorf("files %v, want %v", got, want)
	}
	for name, f := range o.files {
		if b, _ := ds.Content(0, name); !bytes.Equal(b, f.now()) {
			return fmt.Errorf("%s is %q, want %q", name, b, f.now())
		}
	}
	return nil
}

// step performs one random operation on the disk and on the model.
func (o *oracle) step(ctx sim.Context, r *rng.Rand, fails bool) error {
	d := ctx.Disk()
	name, other := rng.Pick(r, []string{"a", "b", "c"}), rng.Pick(r, []string{"a", "b", "c"})
	f := o.files[name]
	missing := func(err error) error {
		if !errors.Is(err, ErrNotExist) {
			return fmt.Errorf("%s does not exist, but the error is %w", name, err)
		}
		return nil
	}
	switch r.Intn(12) {
	case 0, 1:
		err := d.Create(name)
		if f != nil {
			if !errors.Is(err, ErrExist) {
				return fmt.Errorf("%s exists, but the error is %w", name, err)
			}
			return nil
		}
		o.files[name] = &oracleFile{states: []oracleState{{}}}
		o.snapshot()
		return err
	case 2, 3, 4, 5:
		p := make([]byte, r.Intn(3*auditSector))
		for i := range p {
			p[i] = 'A' + byte(r.Intn(26))
		}
		off := r.Intn(4 * auditSector)
		if r.Chance(0.5) && f != nil {
			off = len(f.now())
		}
		_, err := d.WriteAt(name, p, int64(off))
		if f == nil {
			return missing(err)
		}
		if len(p) > 0 {
			next := append([]byte{}, f.now()...)
			for len(next) < off+len(p) {
				next = append(next, 0)
			}
			copy(next[off:], p)
			f.set(next)
		}
		return err
	case 6:
		size := r.Intn(4 * auditSector)
		err := d.Truncate(name, int64(size))
		if f == nil {
			return missing(err)
		}
		next := append([]byte{}, f.now()[:min(size, len(f.now()))]...)
		for len(next) < size {
			next = append(next, 0)
		}
		if len(next) != len(f.now()) {
			f.set(next)
		}
		return err
	case 7:
		err := d.Rename(name, other)
		if f == nil {
			return missing(err)
		}
		if name != other {
			delete(o.files, name)
			o.files[other] = f
			o.snapshot()
		}
		return err
	case 8:
		err := d.Remove(name)
		if f == nil {
			return missing(err)
		}
		delete(o.files, name)
		o.snapshot()
		return err
	case 9, 10:
		var upTo int
		if f != nil {
			upTo = len(f.states) - 1
		}
		d.Sync(name, func(ctx sim.Context, err error) {
			switch {
			case f == nil:
				if err := missing(err); err != nil {
					ctx.Failf("%v", err)
				}
			case err != nil && !fails:
				ctx.Failf("sync failed: %v", err)
			case err != nil:
				f.broken = true
			case !f.broken:
				f.base = max(f.base, upTo)
			}
		})
	case 11:
		upTo := len(o.dirs) - 1
		d.SyncDir(func(ctx sim.Context, err error) {
			if err == nil {
				o.base = max(o.base, upTo)
			} else if !fails {
				ctx.Failf("sync failed: %v", err)
			}
		})
	}
	return nil
}

// auditSetup runs random operations with crashes in between. The outcome of
// every step is compared with the model.
func auditSetup(fails bool) func(s *sim.Sim) error {
	return func(s *sim.Sim) error {
		ds, ok := Of(s)
		if !ok {
			return fmt.Errorf("wrong disks %T", s.Disks())
		}
		ds.maxVersions = 3 // reach the limit often
		o := newOracle()
		s.AddNode("n", newQuiet)
		r := s.Rand("ops")
		if fails {
			if _, err := ds.Inject(Fault{Everywhere: true, SyncError: 0.3}); err != nil {
				return err
			}
		}
		check := func(err error) {
			if err != nil {
				panic(err)
			}
		}
		at := time.Duration(0)
		for range 150 {
			at += r.Duration(0, 2*ms)
			switch {
			case r.Chance(0.05):
				s.At(at, "power failure", func() {
					s.Crash(0)
					check(o.recover(ds))
					s.Restart(0)
				})
			case r.Chance(0.02):
				s.At(at, "kill", func() { s.Kill(0); s.Restart(0) })
			default:
				s.Invoke(at, 0, "op", func(ctx sim.Context, _ sim.Node) { check(o.step(ctx, r, fails)) })
			}
			s.At(at, "compare", func() { check(o.same(ds)) })
		}
		return nil
	}
}

func auditSeed(seed uint64) (sim.Result, *sim.Sim, error) {
	f, err := New(Config{SectorSize: auditSector, SyncLatency: Latency{Base: ms, Jitter: 3 * ms}, Bandwidth: 20_000})
	if err != nil {
		return sim.Result{}, nil, err
	}
	s, err := sim.New(sim.Config{Seed: seed, Disk: f})
	if err != nil {
		return sim.Result{}, nil, err
	}
	if err := auditSetup(seed%4 == 0)(s); err != nil {
		return sim.Result{}, nil, err
	}
	res := s.Run()
	return res, s, s.Err()
}

func TestDiskObeysTheModel(t *testing.T) {
	var total Stats
	for seed := range uint64(1500) {
		_, s, err := auditSeed(seed)
		if err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
		ds, _ := Of(s)
		st := ds.Stats(0)
		total.UnsafeCrashes += st.UnsafeCrashes
		total.TornCrashes += st.TornCrashes
		total.SyncErrors += st.SyncErrors
	}
	if total.UnsafeCrashes < 1000 || total.TornCrashes < 500 || total.SyncErrors < 100 {
		t.Errorf("the audit does not reach the interesting cases: %+v", total)
	}
}

func FuzzDiskObeysTheModel(f *testing.F) {
	f.Add(uint64(0))
	f.Add(uint64(1))
	f.Fuzz(func(t *testing.T, seed uint64) {
		if _, _, err := auditSeed(seed); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSameSeedSameHashDifferentSeedDifferentHash(t *testing.T) {
	hashes := map[trace.Hash]uint64{}
	for seed := range uint64(100) {
		cfg := HDD()
		cfg.SectorSize = auditSector
		f, err := New(cfg)
		if err != nil {
			t.Fatal(err)
		}
		res, err := sim.CheckDeterminism(sim.Config{Seed: seed, Disk: f}, auditSetup(true))
		if err != nil {
			t.Fatal(err)
		}
		if res.Failure != nil {
			t.Fatalf("seed %d: %v", seed, res.Failure)
		}
		if other, dup := hashes[res.Hash]; dup {
			t.Errorf("seeds %d and %d have the same hash", seed, other)
		}
		hashes[res.Hash] = seed
	}
}

// The hash must be the same on every platform and in every version, unless a
// commit says why not.
func TestGoldenHashes(t *testing.T) {
	for seed, want := range map[uint64]string{
		0: "46eba14030256ffbf9cb6b869c6e7464",
		1: "f121fb657407056b1d5f39ee8d957134",
	} {
		res, _, err := auditSeed(seed)
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Hash.String(); got != want {
			t.Errorf("seed %d: hash = %s, want %s", seed, got, want)
		}
	}
}

// The luck of one kind of operation must not depend on how often the others
// happen.
func TestLuckIsIndependent(t *testing.T) {
	run := func(extra int) (out []string) {
		r := newRig(t, 5, Config{SyncLatency: Latency{Jitter: time.Second}})
		r.create("a", "x")
		r.inject(Fault{SyncError: 0.5})
		for range 20 {
			r.do(func(d sim.Disk) {
				for range extra {
					d.ReadFile("a")
					d.WriteAt("a", []byte("y"), 0)
				}
				start := r.s.Now()
				d.SyncDir(func(_ sim.Context, err error) { out = append(out, fmt.Sprint(r.s.Now()-start, err)) })
			})
			r.s.RunFor(time.Second)
		}
		return out
	}
	if a, b := run(0), run(3); !slices.Equal(a, b) {
		t.Errorf("syncs changed:\n%v\n%v", a, b)
	}
}

func BenchmarkAppendAndSync(b *testing.B) {
	r := newRig(b, 1, SSD())
	r.do(func(d sim.Disk) { r.must(d.Create("log")) })
	record := make([]byte, 100)
	b.SetBytes(int64(len(record)))
	n := 0
	var next func(ctx sim.Context, err error)
	next = func(ctx sim.Context, err error) {
		r.must(err)
		if n++; n > b.N {
			return
		}
		if n%100_000 == 0 {
			r.must(ctx.Disk().Truncate("log", 0))
		}
		if _, err := ctx.Disk().Append("log", record); err != nil {
			b.Fatal(err)
		}
		ctx.Disk().Sync("log", next)
	}
	b.ResetTimer()
	r.s.Invoke(0, 0, "", func(ctx sim.Context, _ sim.Node) { next(ctx, nil) })
	r.s.Run()
}
