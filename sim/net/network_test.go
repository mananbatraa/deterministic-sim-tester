package net

import (
	"fmt"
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
func perfect() LinkConfig                                  { return LinkConfig{} }
func with(edit func(*LinkConfig)) (c LinkConfig)           { edit(&c); return c }
func packet(from, to sim.NodeID, at time.Duration) sim.Packet {
	return sim.Packet{SentAt: at, From: from, To: to}
}

// build returns a run of n idle nodes, for tests that call Route directly.
func build(t testing.TB, seed uint64, n int, cfg Config) (*sim.Sim, *Network, *trace.Recorder) {
	t.Helper()
	f, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := &trace.Recorder{}
	s, err := sim.New(sim.Config{Seed: seed, Network: f, Trace: rec})
	if err != nil {
		t.Fatal(err)
	}
	for range n {
		s.AddNode("node", newQuiet)
	}
	nw, ok := Of(s)
	if !ok {
		t.Fatal("Of does not find the network")
	}
	return s, nw, rec
}

func inject(t testing.TB, n *Network, f Fault) sim.FaultID {
	t.Helper()
	id, err := n.Inject(f)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestZeroConfigIsAPerfectNetwork(t *testing.T) {
	_, n, _ := build(t, 1, 2, Config{})
	for range 1000 {
		if d, reason := n.Route(packet(0, 1, 5), nil); len(d) != 1 || d[0] != 0 || reason != "" {
			t.Fatalf("delays %v, reason %q", d, reason)
		}
	}
	if st := n.Stats(); st != (LinkStats{Packets: 1000}) {
		t.Fatalf("stats = %+v", st)
	}
}

func TestOfAnotherNetwork(t *testing.T) {
	s, err := sim.New(sim.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if n, ok := Of(s); ok || n != nil {
		t.Fatal("found a network that is not there")
	}
}

// near fails unless got successes out of n are within five standard deviations
// of probability p. The seeds are fixed, so this cannot flake.
func near(t *testing.T, what string, got uint64, n int, p float64) {
	t.Helper()
	mean := float64(n) * p
	if dev := 5 * math.Sqrt(mean*(1-p)); math.Abs(float64(got)-mean) > dev {
		t.Errorf("%s: %d of %d, want %.0f +- %.0f", what, got, n, mean, dev)
	}
}

func TestProbabilities(t *testing.T) {
	const n = 100_000
	_, nw, _ := build(t, 3, 2, Config{Default: LinkConfig{Loss: 0.2, Duplicate: 0.3, Reorder: 0.05}})
	var lost, twice uint64
	for range n {
		d, reason := nw.Route(packet(0, 1, 0), nil)
		switch len(d) {
		case 0:
			lost++
			if reason != "lost at random" {
				t.Fatalf("reason %q", reason)
			}
		case 2:
			twice++
		}
	}
	near(t, "lost", lost, n, 0.2)
	near(t, "duplicated", twice, n, 0.8*0.3)
	st := nw.Stats()
	near(t, "reordered", st.Reordered, n, 0.8*0.05)
	if st.Lost != lost || st.Duplicated != twice || st.Packets != n {
		t.Errorf("stats %+v, counted %d lost and %d twice", st, lost, twice)
	}
}

func TestCertainties(t *testing.T) {
	_, n, _ := build(t, 3, 2, Config{Default: LinkConfig{Duplicate: 1}})
	for range 100 {
		if d, _ := n.Route(packet(0, 1, 0), nil); len(d) != 2 {
			t.Fatalf("delays %v", d)
		}
	}
	_, n, _ = build(t, 3, 2, Config{Default: LinkConfig{Loss: 1}})
	for range 100 {
		if d, _ := n.Route(packet(0, 1, 0), nil); len(d) != 0 {
			t.Fatalf("delays %v", d)
		}
	}
}

func TestLatencyDistribution(t *testing.T) {
	const n = 50_000
	lat := Latency{Base: 10 * ms, Jitter: 4 * ms, TailChance: 0.1, TailMean: 100 * ms, TailMax: 400 * ms}
	_, nw, _ := build(t, 4, 2, Config{Default: LinkConfig{Latency: lat}})
	var slow uint64
	var sum time.Duration
	quarters := [4]uint64{}
	longest := time.Duration(0)
	for range n {
		d, _ := nw.Route(packet(0, 1, time.Hour), nil)
		x := d[0]
		if x < lat.Base {
			t.Fatalf("%v is below the base", x)
		}
		longest = max(longest, x)
		if x > 14*ms {
			slow++
			continue
		}
		sum += x
		quarters[min(3, (x-lat.Base)/ms)]++
	}
	// A slow packet stays under 14 ms only if both extra parts are tiny.
	near(t, "slow packets", slow, n, 0.1*(1-0.02))
	if mean := sum / time.Duration(n-slow); mean < 11900*time.Microsecond || mean > 12100*time.Microsecond {
		t.Errorf("mean of the uniform part %v, want 12ms", mean)
	}
	for i, q := range quarters {
		near(t, fmt.Sprint("quarter ", i), q, int(n-slow), 0.25)
	}
	if longest < 400*ms || longest > 414*ms {
		t.Errorf("longest %v, want the 400 ms cap plus at most 14 ms", longest)
	}
}

func TestBurstsAreBursty(t *testing.T) {
	const n = 200_000
	b := Burst{Enter: 0.01, Exit: 0.1, Loss: 1}
	_, nw, _ := build(t, 5, 2, Config{Default: LinkConfig{Burst: b}})
	lost, runs, prev := 0, 0, false
	for range n {
		d, reason := nw.Route(packet(0, 1, 0), nil)
		if gone := len(d) == 0; gone {
			lost++
			if !prev {
				runs++
			}
			if reason != "lost in a burst" {
				t.Fatalf("reason %q", reason)
			}
			prev = true
		} else {
			prev = false
		}
	}
	// The stationary share of the bad state is Enter/(Enter+Exit).
	if share := float64(lost) / n; math.Abs(share-1.0/11) > 0.01 {
		t.Errorf("lost %.3f, want about %.3f", share, 1.0/11)
	}
	if mean := float64(lost) / float64(runs); math.Abs(mean-10) > 1 {
		t.Errorf("mean burst %.1f packets, want about 10", mean)
	}
}

func TestOrderedLinks(t *testing.T) {
	arrivals := func(cfg LinkConfig) (first []time.Duration) {
		_, nw, _ := build(t, 6, 2, Config{Default: cfg})
		for i := range 2000 {
			now := time.Duration(i) * ms
			d, _ := nw.Route(packet(0, 1, now), nil)
			first = append(first, now+d[0])
		}
		return first
	}
	overtakes := func(xs []time.Duration) (n int) {
		highest := time.Duration(-1)
		for _, x := range xs {
			if x < highest {
				n++
			}
			highest = max(highest, x)
		}
		return n
	}
	cfg := LinkConfig{Latency: Latency{Jitter: 20 * ms}}
	if n := overtakes(arrivals(cfg)); n < 500 {
		t.Errorf("only %d packets overtaken without Ordered", n)
	}
	cfg.Ordered = true
	if n := overtakes(arrivals(cfg)); n != 0 {
		t.Errorf("%d packets out of order on an ordered link", n)
	}
	cfg.Duplicate = 0.5
	if n := overtakes(arrivals(cfg)); n != 0 {
		t.Errorf("duplicates put %d packets out of order", n)
	}
	// Only the packets picked by Reorder may be late, and nobody waits for
	// them.
	cfg.Reorder, cfg.ReorderDelay = 0.05, time.Second
	xs := arrivals(cfg)
	if n := overtakes(xs); n < 1000 {
		t.Errorf("reordering left only %d packets behind", n)
	}
	late := 0
	for i, x := range xs {
		if x > time.Duration(i)*ms+40*ms {
			late++
		}
	}
	if late < 50 || late > 150 {
		t.Errorf("%d of 2000 packets are late, want about 100", late)
	}
}

func TestDefaultReorderDelay(t *testing.T) {
	_, nw, _ := build(t, 7, 2, Config{Default: LinkConfig{Reorder: 1}})
	longest := time.Duration(0)
	for range 2000 {
		d, _ := nw.Route(packet(0, 1, 0), nil)
		longest = max(longest, d[0])
	}
	if longest > DefaultReorderDelay || longest < DefaultReorderDelay*9/10 {
		t.Errorf("longest delay %v, want just under %v", longest, DefaultReorderDelay)
	}
}

func TestDuplicateTrailsTheOriginal(t *testing.T) {
	_, nw, _ := build(t, 8, 2, Config{Default: LinkConfig{Duplicate: 1, Latency: Latency{Base: 5 * ms, Jitter: 5 * ms}}})
	different := false
	for range 500 {
		d, _ := nw.Route(packet(0, 1, 0), nil)
		gap := d[1] - d[0]
		if gap < 5*ms || gap > 10*ms {
			t.Fatalf("copies at %v", d)
		}
		different = different || gap != d[0]
	}
	if !different {
		t.Error("both copies share their latency draw")
	}
}

func TestBandwidth(t *testing.T) {
	_, nw, _ := build(t, 9, 3, Config{Default: LinkConfig{
		Bandwidth: 1000, QueueLimit: 250 * ms, Latency: Latency{Base: 7 * ms},
	}})
	send := func(to sim.NodeID, at time.Duration, size int) string {
		p := packet(0, to, at)
		p.Size = size
		d, reason := nw.Route(p, nil)
		if len(d) == 0 {
			return reason
		}
		return d[0].String()
	}
	for i, tt := range []struct {
		to   sim.NodeID
		at   time.Duration
		size int
		want string
	}{
		{1, 0, 100, "107ms"},          // 100 bytes at 1000 B/s, plus latency
		{1, 0, 100, "207ms"},          // waits for the first
		{2, 0, 100, "107ms"},          // another link has its own queue
		{1, 50 * ms, 100, "257ms"},    // still 150 ms of queue ahead
		{1, 50 * ms, 100, "357ms"},    // exactly at the limit is fine
		{1, 50 * ms, 1, "queue full"}, // 350 ms of queue
		{1, 100 * ms, 1, "queue full"},
		{1, 150 * ms, 1, "258ms"},       // the dropped packets took no space
		{1, 10 * time.Second, 0, "7ms"}, // idle again
	} {
		if got := send(tt.to, tt.at, tt.size); got != tt.want {
			t.Errorf("packet %d: %s, want %s", i, got, tt.want)
		}
	}
	if st := nw.LinkStats(Link{0, 1}); st.Overflowed != 2 || st.Packets != 8 {
		t.Errorf("stats = %+v", st)
	}
}

func TestTransmission(t *testing.T) {
	for _, tt := range []struct {
		size uint64
		bw   int64
		want time.Duration
	}{
		{0, 1, 0},
		{1, 1, time.Second},
		{1, 3, 333333334}, // rounded up
		{1500, 125_000_000, 12 * time.Microsecond},
		{9_223_372_036, 1, 9_223_372_036 * time.Second}, // the longest that fits
		{9_223_372_037, 1, math.MaxInt64},
		{18_446_744_074, 1, math.MaxInt64}, // needs more than 64 bits
		{math.MaxInt64, 1, math.MaxInt64},
		{math.MaxInt64, math.MaxInt64, time.Second},
	} {
		if got := transmission(tt.size, tt.bw); got != tt.want {
			t.Errorf("transmission(%d, %d) = %d, want %d", tt.size, tt.bw, got, tt.want)
		}
	}
}

func TestUniformIncludesBothEnds(t *testing.T) {
	if lo, hi := uniform(0, 5), uniform(math.MaxUint64, 5); lo != 0 || hi != 5 {
		t.Errorf("range [%d, %d], want [0, 5]", lo, hi)
	}
}

// Two decisions about one packet must not share a random value.
func TestDecisionsAreIndependent(t *testing.T) {
	const n = 50_000
	_, nw, _ := build(t, 12, 2, Config{Default: LinkConfig{Duplicate: 0.5, Reorder: 0.5}})
	var both uint64
	for range n {
		// Without other latency, only a reordered packet takes any time.
		if d, _ := nw.Route(packet(0, 1, 0), nil); len(d) == 2 && d[0] > 0 {
			both++
		}
	}
	near(t, "duplicated and reordered", both, n, 0.25)

	_, nw, _ = build(t, 12, 2, Config{Default: LinkConfig{Loss: 0.5, Burst: Burst{Enter: 0.5, Exit: 0.5, Loss: 0.5}}})
	var alive uint64
	for range n {
		if d, _ := nw.Route(packet(0, 1, 0), nil); len(d) == 1 {
			alive++
		}
	}
	near(t, "survived both kinds of loss", alive, n, 0.5*0.75)
}

func TestHugeDelaysSaturate(t *testing.T) {
	huge := LinkConfig{
		Latency: Latency{Base: math.MaxInt64, Jitter: math.MaxInt64, TailChance: 1, TailMean: math.MaxInt64},
		Reorder: 1, ReorderDelay: math.MaxInt64, Duplicate: 1, Bandwidth: 1, Ordered: true,
	}
	_, nw, _ := build(t, 1, 2, Config{Default: huge})
	inject(t, nw, Fault{Everywhere: true, Delay: math.MaxInt64, Jitter: math.MaxInt64})
	for i := range 100 {
		p := packet(0, 1, time.Duration(i)*time.Hour)
		p.Size = 1 << 30
		d, _ := nw.Route(p, nil)
		if len(d) != 2 || d[0] < 0 || d[1] < d[0] {
			t.Fatalf("delays %v", d)
		}
	}
}

func TestOverrides(t *testing.T) {
	fixed := func(d time.Duration) LinkConfig { return LinkConfig{Latency: Latency{Base: d}} }
	links := Between(ids(0, 1), ids(2))
	cfg := Config{Default: fixed(1), Overrides: []Override{
		{Links: links, Config: fixed(2)},
		{Links: []Link{{0, 2}}, Config: fixed(3)},
	}}
	f, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	links[0] = Link{0, 1} // must not reach into the factory
	cfg.Overrides[1].Config = fixed(99)
	s, err := sim.New(sim.Config{Network: f})
	if err != nil {
		t.Fatal(err)
	}
	n, _ := Of(s)
	for _, tt := range []struct {
		l    Link
		want time.Duration
	}{{Link{0, 1}, 1}, {Link{1, 0}, 1}, {Link{1, 2}, 2}, {Link{2, 1}, 2}, {Link{2, 0}, 2}, {Link{0, 2}, 3}} {
		if d, _ := n.Route(packet(tt.l.From, tt.l.To, 0), nil); d[0] != tt.want {
			t.Errorf("%v: latency %d, want %d", tt.l, d[0], tt.want)
		}
	}
}

func TestLinkStatsOfUnusedLinks(t *testing.T) {
	_, n, _ := build(t, 1, 3, Config{})
	n.Route(packet(1, 1+1, 0), nil)
	for _, l := range []Link{{-1, 0}, {0, -1}, {0, 1}, {1, 0}, {1, 9}, {9, 1}} {
		if st := n.LinkStats(l); st != (LinkStats{}) {
			t.Errorf("%v: %+v", l, st)
		}
	}
}

func TestInvalidConfigs(t *testing.T) {
	nan := math.NaN()
	for want, c := range map[string]LinkConfig{
		"Latency.Base":       with(func(c *LinkConfig) { c.Latency.Base = -1 }),
		"Latency.Jitter":     with(func(c *LinkConfig) { c.Latency.Jitter = -1 }),
		"Latency.TailChance": with(func(c *LinkConfig) { c.Latency.TailChance = nan }),
		"Latency.TailMean":   with(func(c *LinkConfig) { c.Latency.TailMean = -1 }),
		"Latency.TailMax":    with(func(c *LinkConfig) { c.Latency.TailMax = -1 }),
		"Loss":               with(func(c *LinkConfig) { c.Loss = 1.5 }),
		"Burst.Enter":        with(func(c *LinkConfig) { c.Burst.Enter = -0.1 }),
		"Burst.Exit is":      with(func(c *LinkConfig) { c.Burst.Exit = math.Inf(1) }),
		"Burst.Loss":         with(func(c *LinkConfig) { c.Burst.Loss = 2 }),
		"never end":          with(func(c *LinkConfig) { c.Burst.Enter = 0.1 }),
		"Duplicate":          with(func(c *LinkConfig) { c.Duplicate = -1 }),
		"Reorder is":         with(func(c *LinkConfig) { c.Reorder = 7 }),
		"ReorderDelay":       with(func(c *LinkConfig) { c.ReorderDelay = -1 }),
		"Bandwidth":          with(func(c *LinkConfig) { c.Bandwidth = -1 }),
		"QueueLimit":         with(func(c *LinkConfig) { c.QueueLimit = -1 }),
	} {
		for _, cfg := range []Config{{Default: c}, {Overrides: []Override{{Links: []Link{{0, 1}}, Config: c}}}} {
			if f, err := New(cfg); err == nil || f != nil || !strings.Contains(err.Error(), want) {
				t.Errorf("%s: err = %v", want, err)
			}
		}
	}
	for want, links := range map[string][]Link{
		"no links": nil, "negative": {{-1, 0}}, "itself": {{0, 1}, {2, 2}},
	} {
		if _, err := New(Config{Overrides: []Override{{Links: links}}}); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("links %v: err = %v", links, err)
		}
	}
}

func TestPresetsAreValid(t *testing.T) {
	for name, c := range map[string]LinkConfig{"LAN": LAN(), "WAN": WAN(), "Hostile": Hostile(), "perfect": perfect()} {
		if err := c.validate(); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The luck of a packet must depend on its place on the link and nothing else.
func TestLuckIsIndependent(t *testing.T) {
	const packets = 400
	type fate struct {
		delays string
		reason string
	}
	// play sends packets over link 0>1 and returns what became of them. meddle
	// runs before each packet.
	play := func(cfg LinkConfig, meddle func(n *Network, i int)) (out []fate) {
		_, n, _ := build(t, 11, 4, Config{Default: cfg})
		for i := range packets {
			if meddle != nil {
				meddle(n, i)
			}
			d, reason := n.Route(packet(0, 1, time.Duration(i)*time.Second), nil)
			out = append(out, fate{fmt.Sprint(d), reason})
		}
		return out
	}
	base := play(Hostile(), nil)

	t.Run("of traffic on other links", func(t *testing.T) {
		got := play(Hostile(), func(n *Network, i int) {
			for range i % 5 {
				n.Route(packet(1, 0, 0), nil)
				n.Route(packet(2, 3, 0), nil)
			}
		})
		if !slices.Equal(got, base) {
			t.Error("other links changed the outcome")
		}
	})
	t.Run("of faults that are over", func(t *testing.T) {
		got := play(Hostile(), func(n *Network, i int) {
			switch i {
			case 100:
				inject(t, n, Cut("cut", []Link{{0, 1}}))
			case 150:
				n.Heal()
				inject(t, n, Fault{Links: []Link{{0, 1}}, Loss: 0.5, Delay: ms, Duplicate: 0.5})
			case 200:
				n.Heal()
			}
		})
		if !slices.Equal(got[:100], base[:100]) || !slices.Equal(got[200:], base[200:]) {
			t.Error("packets outside the fault changed")
		}
		if slices.Equal(got[100:150], base[100:150]) || slices.Equal(got[150:200], base[150:200]) {
			t.Error("the faults did nothing")
		}
	})
	t.Run("of switched off features", func(t *testing.T) {
		c := Hostile()
		c.Duplicate = 0
		for i, f := range play(c, nil) {
			first, _, _ := strings.Cut(strings.Trim(base[i].delays, "[]"), " ")
			if strings.Trim(f.delays, "[]") != first || f.reason != base[i].reason {
				t.Fatalf("packet %d: %v without duplicates, %v with", i, f, base[i])
			}
		}
	})
	t.Run("but not of the link", func(t *testing.T) {
		_, n, _ := build(t, 11, 2, Config{Default: Hostile()})
		same := 0
		for i := range packets {
			d, _ := n.Route(packet(1, 0, time.Duration(i)*time.Second), nil)
			if len(d) > 0 && fmt.Sprint(d) == base[i].delays {
				same++
			}
		}
		if same > 3 {
			t.Errorf("%d packets had the same luck in both directions", same)
		}
	})
}

func BenchmarkRoute(b *testing.B) {
	for _, bc := range []struct {
		name string
		cfg  LinkConfig
	}{{"perfect", perfect()}, {"lan", LAN()}, {"hostile", Hostile()}} {
		b.Run(bc.name, func(b *testing.B) {
			_, n, _ := build(b, 1, 2, Config{Default: bc.cfg})
			var buf []time.Duration
			b.ReportAllocs()
			for b.Loop() {
				buf, _ = n.Route(packet(0, 1, 0), buf[:0])
			}
		})
	}
}
