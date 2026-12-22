package net

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

const (
	chaosNodes = 5
	chaosEnd   = 2 * time.Second
)

// chatter sends numbered packets to random peers and never answers, so the
// load does not depend on what the network delivers.
type chatter struct{ sent int }

type note struct {
	N   int
	Pad []byte
}

func (c *chatter) Start(ctx sim.Context) { ctx.SetTimer(0, "send") }

func (c *chatter) Receive(sim.Context, sim.NodeID, sim.Message) {}

func (c *chatter) Timer(ctx sim.Context, _ sim.TimerID, _ string) {
	if ctx.Now() >= chaosEnd {
		return
	}
	r := ctx.Rand()
	to := rng.Pick(r, ctx.Nodes())
	c.sent++
	ctx.Send(to, note{c.sent, make([]byte, r.Intn(200))})
	ctx.SetTimer(r.Duration(ms, 20*ms), "send")
}

func randomLinkConfig(r *rng.Rand) LinkConfig {
	// p switches each feature off half of the time.
	p := func(limit float64) float64 {
		if r.Chance(0.5) {
			return 0
		}
		return r.Float64() * limit
	}
	c := LinkConfig{
		Latency: Latency{
			Base: r.Duration(0, 30*ms), Jitter: r.Duration(0, 30*ms),
			TailChance: p(0.2), TailMean: r.Duration(0, 200*ms), TailMax: r.Duration(0, time.Second),
		},
		Ordered: r.Chance(0.5), Loss: p(0.3), Duplicate: p(0.3), Reorder: p(0.3), ReorderDelay: r.Duration(0, 300*ms),
		Burst: Burst{Enter: p(0.1), Exit: 0.05 + p(0.5), Loss: p(1)},
	}
	if r.Chance(0.3) {
		c.Bandwidth = int64(r.IntRange(5_000, 100_000))
		c.QueueLimit = r.Duration(0, 200*ms)
	}
	return c
}

func randomFault(r *rng.Rand, i int, nodes []sim.NodeID) Fault {
	p := slices.Clone(nodes)
	r.Shuffle(len(p), func(i, j int) { p[i], p[j] = p[j], p[i] })
	k := r.IntRange(1, len(p)-1)
	f := Fault{Name: fmt.Sprint("fault ", i)}
	switch r.Intn(7) {
	case 0:
		f.Links = Split(p[:k], p[k:])
	case 1:
		f.Links = OneWay(p[:k], p[k:])
	case 2:
		f.Links = Bridge(p[:2], p[2], p[3:])
	case 3:
		f.Links = Ring(p)
	case 4:
		f.Links = Isolate(p[0], p)
	case 5:
		f.Everywhere = true
	case 6:
		f.Links = []Link{{p[0], p[1]}}
	}
	if r.Chance(0.6) {
		f.Block, f.SpareInFlight = true, r.Chance(0.3)
		return f
	}
	f.Delay, f.Jitter = r.Duration(1, 100*ms), r.Duration(0, 50*ms)
	f.Loss, f.Duplicate, f.Reorder = r.Float64()/2, r.Float64()/2, r.Float64()/2
	return f
}

// chaosConfig derives the whole network from the seed.
func chaosConfig(seed uint64) (sim.Config, Config, error) {
	r := rng.New(seed).Fork("test/config")
	cfg := Config{Default: randomLinkConfig(r)}
	for range r.Intn(3) {
		a, b := sim.NodeID(r.Intn(chaosNodes)), sim.NodeID(r.Intn(chaosNodes-1))
		if b >= a {
			b++
		}
		cfg.Overrides = append(cfg.Overrides, Override{Links: []Link{{a, b}}, Config: randomLinkConfig(r)})
	}
	f, err := New(cfg)
	return sim.Config{Seed: seed, Network: f}, cfg, err
}

// chaosSetup runs chatterers under random overlapping faults. Every fault is
// over by chaosEnd.
func chaosSetup(s *sim.Sim) error {
	n, ok := Of(s)
	if !ok {
		return fmt.Errorf("wrong network %T", s.Network())
	}
	for range chaosNodes {
		s.AddNode("chatter", func(sim.NodeID) sim.Node { return &chatter{} })
	}
	for _, p := range planFaults(s.Rand("faults"), s.Nodes()) {
		s.At(p.from, "inject", func() {
			id, err := n.Inject(p.fault)
			if err != nil {
				panic(err)
			}
			s.At(p.to, "clear", func() { n.Clear(id) })
		})
	}
	return nil
}

type plannedFault struct {
	fault    Fault
	from, to time.Duration
}

func planFaults(r *rng.Rand, nodes []sim.NodeID) []plannedFault {
	plan := make([]plannedFault, r.Intn(8))
	for i := range plan {
		p := &plan[i]
		p.fault = randomFault(r, i, nodes)
		p.from = r.Duration(0, chaosEnd)
		p.to = r.Duration(p.from, chaosEnd)
	}
	return plan
}

// audit replays a finished run from its trace alone and checks every packet
// against a naive model of the partitions.
func audit(events []trace.Event, faults map[string]Fault, ordered func(Link) bool) error {
	type sent struct {
		link   Link
		at     time.Duration
		copies int
	}
	msgs := map[uint64]*sent{}
	active := map[uint64]Fault{}
	lastInOrder := map[Link]uint64{}
	blocked := func(l Link, inFlight bool) bool {
		for _, f := range active {
			if f.Block && (f.Everywhere || slices.Contains(f.Links, l)) && (!inFlight || !f.SpareInFlight) {
				return true
			}
		}
		return false
	}
	for _, e := range events {
		switch e.Kind {
		case trace.KindFaultStart:
			active[e.Ref] = faults[e.Name]
		case trace.KindFaultEnd:
			delete(active, e.Ref)
		case trace.KindSend:
			msgs[e.Ref] = &sent{link: Link{sim.NodeID(e.Node), sim.NodeID(e.Peer)}, at: e.At}
		case trace.KindDeliver:
			m := msgs[e.Ref]
			m.copies++
			if m.link.From == m.link.To {
				continue
			}
			if m.copies > 2 {
				return fmt.Errorf("%v: copy number %d", e, m.copies)
			}
			if blocked(m.link, true) {
				return fmt.Errorf("%v: arrived over a cut link", e)
			}
			if m.copies == 1 && ordered(m.link) {
				if e.Ref < lastInOrder[m.link] {
					return fmt.Errorf("%v: arrived after packet %d on an ordered link", e, lastInOrder[m.link])
				}
				lastInOrder[m.link] = e.Ref
			}
		case trace.KindDrop:
			m := msgs[e.Ref]
			m.copies++
			atSend := e.At == m.at
			isBlocked := len(e.Detail) > 7 && e.Detail[:7] == "blocked"
			isCut := len(e.Detail) > 3 && e.Detail[:3] == "cut"
			if isBlocked && (!atSend || !blocked(m.link, false)) || isCut && !blocked(m.link, true) {
				return fmt.Errorf("%v: no fault explains this", e)
			}
			if !isBlocked && !isCut && blocked(m.link, false) {
				return fmt.Errorf("%v: the packet was sent into a cut link but dropped for another reason", e)
			}
		}
	}
	for id, m := range msgs {
		if m.copies == 0 {
			return fmt.Errorf("packet %d (%v) vanished", id, m.link)
		}
	}
	return nil
}

func auditSeed(seed uint64) error {
	cfg, netCfg, err := chaosConfig(seed)
	if err != nil {
		return err
	}
	rec := &trace.Recorder{}
	cfg.Trace = rec
	s, err := sim.New(cfg)
	if err != nil {
		return err
	}
	if err := chaosSetup(s); err != nil {
		return err
	}
	// The plan comes from a named stream, so a fork draws the same one again.
	faults := map[string]Fault{}
	for _, p := range planFaults(rng.New(seed).Fork("user/faults"), s.Nodes()) {
		faults[p.fault.Name] = p.fault
	}
	res := s.Run()
	if res.Failure != nil {
		return res.Failure
	}
	n, _ := Of(s)
	if len(n.ActiveFaults()) != 0 || s.ActiveFaults() != 0 {
		return fmt.Errorf("faults left at the end")
	}
	// Reordering on purpose, by the configuration or a fault, breaks order.
	ordered := func(l Link) bool {
		c := netCfg.Default
		for _, o := range netCfg.Overrides {
			if o.Links[0] == l {
				c = o.Config
			}
		}
		return c.Ordered && n.LinkStats(l).Reordered == 0
	}
	if err := audit(rec.Events, faults, ordered); err != nil {
		return err
	}
	st, ns := res.Stats, n.Stats()
	if st.Sent+st.Duplicated != st.Delivered+st.Dropped {
		return fmt.Errorf("copies not conserved: %+v", st)
	}
	if ns.Duplicated != st.Duplicated || ns.Blocked+ns.CutInFlight+ns.Overflowed+ns.Lost != st.Dropped {
		return fmt.Errorf("network counts %+v, engine counts %+v", ns, st)
	}
	return nil
}

func TestNetworkObeysTheLaws(t *testing.T) {
	for seed := range uint64(400) {
		if err := auditSeed(seed); err != nil {
			t.Fatalf("seed %d: %v", seed, err)
		}
	}
}

func FuzzNetworkObeysTheLaws(f *testing.F) {
	f.Add(uint64(1))
	f.Add(uint64(1 << 63))
	f.Fuzz(func(t *testing.T, seed uint64) {
		if err := auditSeed(seed); err != nil {
			t.Fatal(err)
		}
	})
}

func TestSameSeedSameHashDifferentSeedDifferentHash(t *testing.T) {
	seen := map[trace.Hash]uint64{}
	for seed := range uint64(100) {
		cfg, _, err := chaosConfig(seed)
		if err != nil {
			t.Fatal(err)
		}
		res, err := sim.CheckDeterminism(cfg, chaosSetup)
		if err != nil {
			t.Fatal(err)
		}
		if res.Failure != nil {
			t.Fatal(res.Failure)
		}
		if prev, dup := seen[res.Hash]; dup {
			t.Fatalf("seeds %d and %d share a hash", prev, seed)
		}
		seen[res.Hash] = seed
	}
}

// The hash of a fixed setup must be the same on every platform. The setup is
// spelled out here so that only the engine and the network can move it.
func TestGoldenHashes(t *testing.T) {
	f, err := New(Config{Default: Hostile(), Overrides: []Override{{Links: Between(ids(0), ids(1)), Config: WAN()}}})
	if err != nil {
		t.Fatal(err)
	}
	for seed, want := range map[uint64]string{
		1: "61ea326ac3352ad9ef9092d447e282d2",
		2: "cf46306cbcd168afe99834ed4ad915dc",
	} {
		s, err := sim.New(sim.Config{Seed: seed, Network: f})
		if err != nil {
			t.Fatal(err)
		}
		if err := chaosSetup(s); err != nil {
			t.Fatal(err)
		}
		if got := s.Run().Hash.String(); got != want {
			t.Errorf("seed %d: hash %s, want %s", seed, got, want)
		}
	}
}
