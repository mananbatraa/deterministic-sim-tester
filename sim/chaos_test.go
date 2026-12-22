package sim

import (
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// gossiper does random legal things. It exists to exercise the engine, not to
// be a sensible protocol.
type gossiper struct {
	timers []TimerID
	seen   int
}

type rumor struct {
	Hops int
	Tags map[string]int
	Body []byte
}

func (g *gossiper) act(ctx Context, hops int) {
	r := ctx.Rand()
	for range r.IntRange(0, 2) {
		if hops <= 0 {
			break
		}
		body := make([]byte, r.IntRange(0, 8))
		_, _ = r.Read(body)
		ctx.Send(rng.Pick(r, ctx.Nodes()), &rumor{Hops: hops - 1, Tags: map[string]int{"a": hops, "b": g.seen}, Body: body})
	}
	// Rare enough that activity dies out between kicks instead of growing
	// until the event budget stops the run.
	if r.Chance(0.25) {
		g.timers = append(g.timers, ctx.SetTimer(r.Duration(0, 40*time.Millisecond), "t"))
	}
	if len(g.timers) > 0 && r.Chance(0.3) {
		ctx.CancelTimer(rng.Pick(r, g.timers))
	}
	if r.Chance(0.2) {
		ctx.Stable().Put(fmt.Sprint("k", r.Intn(3)), []byte{byte(g.seen)})
	}
	if r.Chance(0.1) {
		ctx.Logf("seen %d", g.seen)
	}
}

func (g *gossiper) Start(ctx Context) {
	ctx.SetTimer(5*time.Millisecond, "kick")
	g.act(ctx, 4)
}

func (g *gossiper) Receive(ctx Context, _ NodeID, msg Message) {
	g.seen++
	g.act(ctx, msg.(*rumor).Hops)
}

func (g *gossiper) Timer(ctx Context, _ TimerID, tag string) {
	if tag == "kick" {
		ctx.SetTimer(20*time.Millisecond, "kick")
	}
	g.act(ctx, 3)
}

// roughNet loses, repeats and delays.
type roughNet struct{ r *rng.Rand }

func (n roughNet) Route(_ Packet, buf []time.Duration) ([]time.Duration, string) {
	for range n.r.IntRange(0, 2) {
		buf = append(buf, n.r.ExpDuration(5*time.Millisecond, 100*time.Millisecond))
	}
	return buf, "rough"
}

// Admit loses a few packets on arrival.
func (n roughNet) Admit(Packet) (bool, string) { return !n.r.Chance(0.05), "rough landing" }

func chaosConfig(seed uint64) Config {
	return Config{
		Seed: seed, MaxTime: 500 * time.Millisecond, MaxEvents: 50_000,
		Network: func(r *rng.Rand) Network { return roughNet{r} },
	}
}

// chaosSetup runs up to five gossipers under random crashes, restarts, pauses
// and resumes.
func chaosSetup(s *Sim) error {
	r := s.Rand("faults")
	n := r.IntRange(1, 5)
	for i := range n {
		s.AddNode(fmt.Sprint("g", i), func(NodeID) Node { return &gossiper{} })
	}
	for range r.IntRange(0, 30) {
		at := r.Duration(0, 500*time.Millisecond)
		id := NodeID(r.Intn(n))
		switch r.Intn(5) {
		case 0:
			s.At(at, "crash", func() { s.Crash(id) })
		case 1:
			s.At(at, "restart", func() { s.Restart(id) })
		case 2:
			s.At(at, "pause", func() { s.Pause(id) })
		case 3:
			s.At(at, "resume", func() { s.Resume(id) })
		case 4:
			s.Invoke(at, id, "poke", func(ctx Context, n Node) { n.(*gossiper).act(ctx, 4) })
		}
	}
	return nil
}

func chaosRun(t *testing.T, seed uint64, drive func(*Sim)) Result {
	t.Helper()
	s, err := New(chaosConfig(seed))
	if err != nil {
		t.Fatal(err)
	}
	if err := chaosSetup(s); err != nil {
		t.Fatal(err)
	}
	if drive != nil {
		drive(s)
	}
	res := s.Run()
	mustPass(t, res)
	return res
}

func TestSameSeedSameHashDifferentSeedDifferentHash(t *testing.T) {
	seen := map[trace.Hash]uint64{}
	for seed := range uint64(200) {
		res, err := CheckDeterminism(chaosConfig(seed), chaosSetup)
		if err != nil {
			t.Fatal(err)
		}
		mustPass(t, res)
		if prev, dup := seen[res.Hash]; dup {
			t.Fatalf("seeds %d and %d share a hash", prev, seed)
		}
		seen[res.Hash] = seed
	}
}

// Golden hashes catch platform dependence (CI and laptops must agree) and
// accidental changes to event order, which would invalidate saved seeds.
func TestGoldenHashes(t *testing.T) {
	for seed, want := range map[uint64]string{
		1: "dcd8f52459d6169168b0587bb3b201f0",
		2: "efbf8e06de18d787abff1b00dfdd58bb",
	} {
		if got := chaosRun(t, seed, nil).Hash.String(); got != want {
			t.Errorf("seed %d: hash %s, want %s", seed, got, want)
		}
	}
}

// The scheduler must have no influence: run seeds on many goroutines at
// several GOMAXPROCS settings and compare with a sequential run.
func TestHashIndependentOfParallelism(t *testing.T) {
	const seeds = 40
	var want [seeds]trace.Hash
	for i := range want {
		want[i] = chaosRun(t, uint64(i), nil).Hash
	}
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(0))
	for _, procs := range []int{1, 2, 8} {
		runtime.GOMAXPROCS(procs)
		var got [seeds]Result
		var errs [seeds]error
		var wg sync.WaitGroup
		for i := range got {
			wg.Add(1)
			go func() {
				defer wg.Done()
				s, err := New(chaosConfig(uint64(i)))
				if err != nil {
					errs[i] = err
					return
				}
				errs[i] = chaosSetup(s)
				got[i] = s.Run()
			}()
		}
		wg.Wait()
		for i := range got {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			if got[i].Hash != want[i] {
				t.Errorf("GOMAXPROCS=%d seed %d: hash changed", procs, i)
			}
		}
	}
}

// audit checks a complete trace against the engine's promises, using nothing
// but the trace and the final counters.
func audit(events []trace.Event, s *Sim) error {
	type msgState struct {
		lamport uint64
		name    string
		digest  uint64
		from    int
		to      int
	}
	msgs := map[uint64]msgState{}
	timers := map[uint64]int{} // armed timer -> node
	up := map[int]bool{}
	paused := map[int]bool{}
	lamport := map[int]uint64{}
	var st Stats
	var last time.Duration
	for i, e := range events {
		if e.Seq != uint64(i+1) {
			return fmt.Errorf("%v: sequence gap", e)
		}
		if e.At < last {
			return fmt.Errorf("%v: time went backwards from %v", e, last)
		}
		last = e.At
		ownEvent := e.Kind != trace.KindDrop && e.Kind != trace.KindControl && e.Kind != trace.KindFailure &&
			e.Kind != trace.KindFaultStart && e.Kind != trace.KindFaultEnd
		if ownEvent {
			if e.Lamport <= lamport[e.Node] {
				return fmt.Errorf("%v: Lamport clock did not advance from %d", e, lamport[e.Node])
			}
			lamport[e.Node] = e.Lamport
		}
		switch e.Kind {
		case trace.KindBoot:
			if up[e.Node] {
				return fmt.Errorf("%v: node was already up", e)
			}
			up[e.Node] = true
			st.Boots++
			continue
		case trace.KindCrash:
			up[e.Node], paused[e.Node] = false, false
			for id, n := range timers {
				if n == e.Node {
					delete(timers, id)
				}
			}
			st.Crashes++
			continue
		case trace.KindPause:
			paused[e.Node] = true
			st.Pauses++
			continue
		case trace.KindResume:
			if !paused[e.Node] {
				return fmt.Errorf("%v: node was not paused", e)
			}
			paused[e.Node] = false
			continue
		case trace.KindDrop:
			if e.Peer != trace.NoNode { // a message rather than a call
				st.Dropped++
			}
			continue
		case trace.KindControl, trace.KindFaultStart, trace.KindFaultEnd:
			continue
		}
		if !up[e.Node] || paused[e.Node] {
			return fmt.Errorf("%v: node acted while up=%v paused=%v", e, up[e.Node], paused[e.Node])
		}
		switch e.Kind {
		case trace.KindSend:
			if _, dup := msgs[e.Ref]; dup {
				return fmt.Errorf("%v: message ID reused", e)
			}
			msgs[e.Ref] = msgState{e.Lamport, e.Name, e.Digest, e.Node, e.Peer}
			st.Sent++
		case trace.KindDeliver:
			m, ok := msgs[e.Ref]
			if !ok {
				return fmt.Errorf("%v: delivered but never sent", e)
			}
			if m.from != e.Peer || m.to != e.Node || m.name != e.Name || m.digest != e.Digest {
				return fmt.Errorf("%v: does not match its send %+v", e, m)
			}
			if e.Lamport <= m.lamport {
				return fmt.Errorf("%v: not causally after its send at %d", e, m.lamport)
			}
			st.Delivered++
		case trace.KindTimerSet:
			timers[e.Ref] = e.Node
			st.TimersSet++
		case trace.KindTimerFire, trace.KindTimerCancel:
			if n, ok := timers[e.Ref]; !ok || n != e.Node {
				return fmt.Errorf("%v: timer not armed on this node", e)
			}
			delete(timers, e.Ref)
			if e.Kind == trace.KindTimerFire {
				st.TimersFired++
			} else {
				st.TimersCancelled++
			}
		}
	}

	st.Duplicated = s.stats.Duplicated // not visible in the trace
	if st != s.stats {
		return fmt.Errorf("counters disagree: trace says %+v, engine says %+v", st, s.stats)
	}
	// Every copy of every message is delivered, dropped, queued or held.
	inFlight := uint64(0)
	armed := 0
	for { // draining the queue is fine: the run is over
		_, it, ok := s.queue.Pop()
		if !ok {
			break
		}
		if it.kind == itemMessage {
			inFlight++
		}
		if it.kind == itemTimer {
			armed++
		}
	}
	for _, n := range s.nodes {
		for _, it := range n.backlog {
			if it.kind == itemMessage {
				inFlight++
			}
			if it.kind == itemTimer {
				armed++
			}
		}
		if n.status != StatusUp && len(n.timers)+len(n.backlog) > 0 {
			return fmt.Errorf("node %v is %v but holds events", n.id, n.status)
		}
	}
	if in, out := st.Sent+st.Duplicated, st.Delivered+st.Dropped+inFlight; in != out {
		return fmt.Errorf("messages not conserved: %d copies in, %d accounted for", in, out)
	}
	if armed != len(timers) {
		return fmt.Errorf("%d timers pending in the engine, %d according to the trace", armed, len(timers))
	}
	return nil
}

func auditSeed(seed uint64) error {
	rec := &trace.Recorder{}
	cfg := chaosConfig(seed)
	cfg.Trace = rec
	s, err := New(cfg)
	if err != nil {
		return err
	}
	if err := chaosSetup(s); err != nil {
		return err
	}
	if res := s.Run(); res.Failure != nil {
		return res.Failure
	}
	return audit(rec.Events, s)
}

func TestTraceObeysTheLaws(t *testing.T) {
	for seed := range uint64(500) {
		if err := auditSeed(seed); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

func FuzzTraceObeysTheLaws(f *testing.F) {
	f.Add(uint64(1))
	f.Add(uint64(1 << 63))
	f.Fuzz(func(t *testing.T, seed uint64) {
		if err := auditSeed(seed); err != nil {
			t.Fatal(err)
		}
	})
}

// Changing how much one consumer draws must not disturb the others.
func TestStreamsAreIsolated(t *testing.T) {
	arrivals := func(extra int) (out []time.Duration) {
		s, _ := newSim(t, Config{Seed: 5})
		b := s.AddNode("b", always(&funcNode{receive: func(ctx Context, _ NodeID, _ Message) {
			out = append(out, ctx.Now())
			for range extra {
				ctx.Rand().Uint64()
			}
		}}))
		for range extra {
			s.Rand("workload").Uint64()
		}
		s.AddNode("a", always(&funcNode{start: func(ctx Context) {
			for i := range 20 {
				ctx.Send(b, i)
			}
		}}))
		mustPass(t, s.Run())
		return out
	}
	if a, b := fmt.Sprint(arrivals(0)), fmt.Sprint(arrivals(7)); a != b {
		t.Fatalf("network timings moved:\n%s\n%s", a, b)
	}
}

func TestEachIncarnationHasItsOwnStream(t *testing.T) {
	first := map[int]uint64{}
	s, _ := newSim(t, Config{})
	s.AddNode("a", always(&funcNode{start: func(ctx Context) { first[ctx.Incarnation()] = ctx.Rand().Uint64() }}))
	s.At(1, "bounce", func() { s.Crash(0); s.Restart(0) })
	mustPass(t, s.Run())
	if len(first) != 2 || first[1] == first[2] {
		t.Fatalf("first draws = %v", first)
	}
	x, again, y := s.Rand("x"), s.Rand("x"), s.Rand("y")
	if x != again || x == y {
		t.Fatal("harness streams are not keyed by name")
	}
}

func TestCheckDeterminismFindsLeaks(t *testing.T) {
	t.Run("shared state", func(t *testing.T) {
		runs := 0
		_, err := CheckDeterminism(Config{}, func(s *Sim) error {
			runs++
			tag := fmt.Sprint("run ", runs)
			s.At(1, "same", func() {})
			s.At(2, tag, func() {})
			return nil
		})
		var nd *NondeterminismError
		if !errors.As(err, &nd) || nd.Divergence == nil || nd.Divergence.Index != 1 {
			t.Fatalf("err = %v", err)
		}
		if !strings.Contains(err.Error(), "diverge at event 2") || !strings.Contains(err.Error(), "run 2") {
			t.Fatalf("unhelpful error: %v", err)
		}
	})
	t.Run("map iteration", func(t *testing.T) {
		peers := map[string]int{}
		for i := range 64 {
			peers[fmt.Sprint(i)] = i
		}
		_, err := CheckDeterminism(Config{}, func(s *Sim) error {
			s.AddNode("a", always(&funcNode{start: func(ctx Context) {
				// Two walks agree by chance now and then; ten pairs do not.
				for range 10 {
					for name := range peers {
						ctx.Logf("%s", name)
					}
				}
			}}))
			return nil
		})
		var nd *NondeterminismError
		if !errors.As(err, &nd) {
			t.Fatalf("map iteration went unnoticed: %v", err)
		}
	})
	t.Run("random draws only", func(t *testing.T) {
		runs := 0
		_, err := CheckDeterminism(Config{}, func(s *Sim) error {
			runs++
			for range runs {
				s.Rand("w").Uint64()
			}
			return nil
		})
		var nd *NondeterminismError
		if !errors.As(err, &nd) || nd.Divergence != nil || !strings.Contains(err.Error(), "random draws") {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestCheckDeterminismErrorsAndTrace(t *testing.T) {
	boom := errors.New("boom")
	if _, err := CheckDeterminism(Config{}, func(*Sim) error { return boom }); !errors.Is(err, boom) {
		t.Errorf("setup error lost: %v", err)
	}
	if _, err := CheckDeterminism(Config{MaxTime: -1}, chaosSetup); err == nil {
		t.Error("config error lost")
	}
	var user trace.Recorder
	res, err := CheckDeterminism(Config{Trace: &user}, func(s *Sim) error {
		s.At(1, "x", func() {})
		return nil
	})
	if err != nil || len(user.Events) != 1 || res.Events != 1 {
		t.Errorf("user trace saw %d events, err %v", len(user.Events), err)
	}
}
