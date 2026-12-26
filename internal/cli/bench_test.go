package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/bench"
	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets"
)

// What was measured goes to standard error, so that standard output depends on
// the arguments only.
func TestBench(t *testing.T) {
	file := filepath.Join(t.TempDir(), "bench.json")
	args := []string{"bench", "abd", "-bug", "small-quorum", "-seed", "7", "-seeds", "4", "-rounds", "1", "-workers", "1, 2", "-json", file}
	out := want(t, args, ExitPass, "abd with bug small-quorum: 4 seeds from 7, 4 failed, 0 unknown", "speedup", "1.00x")
	if strings.Contains(out, "speedup") || strings.Count(out, "\n") != 1 {
		t.Errorf("standard output: %s", out)
	}
	if again := want(t, append(args[:len(args)-3:len(args)-3], "3"), ExitPass); again != out {
		t.Errorf("other workers, other output:\n%s%s", out, again)
	}

	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var m measurement
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&m); err != nil {
		t.Fatal(err)
	}
	if m.Target != "abd" || m.Bug != "small-quorum" || m.Seed != 7 || m.CPUs < 1 || m.Go == "" || m.Work.Seeds != 4 ||
		!strings.Contains(out, m.Work.Digest) || len(m.Speeds) != 2 || m.Speeds[1].Workers != 2 || m.Speeds[1].EventsPerSecond <= 0 {
		t.Errorf("file: %s", data)
	}
}

func TestBenchFindsLeaks(t *testing.T) {
	runs := 0
	leaky := target.Target{
		Name: "leaky", About: "for tests",
		Config: func() (sim.Config, error) { return sim.Config{}, nil },
		Setup: func(s *sim.Sim, _ *target.Gate) (target.Instance, error) {
			runs++
			s.AddNode("n", func(sim.NodeID) sim.Node { return idle{} })
			s.At(time.Duration(runs), "a number that no seed knows", func() {})
			return target.Instance{Faults: fault.Profile{End: time.Second}}, nil
		},
	}
	var out, err bytes.Buffer
	args := []string{"bench", "leaky", "-seeds", "2", "-workers", "1"}
	if code := Run(context.Background(), []target.Target{leaky}, args, &out, &err); code != ExitFail {
		t.Errorf("exit code %d: %s%s", code, &out, &err)
	}
	if !strings.Contains(err.String(), bench.ErrNotDeterministic.Error()) {
		t.Error(err.String())
	}
}

type idle struct{}

func (idle) Start(sim.Context)                            {}
func (idle) Receive(sim.Context, sim.NodeID, sim.Message) {}
func (idle) Timer(sim.Context, sim.TimerID, string)       {}

func TestInterruptedBench(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, err bytes.Buffer
	if code := Run(ctx, targets.All(), []string{"bench", "pingpong"}, &out, &err); code != ExitInterrupted {
		t.Errorf("exit code %d: %s%s", code, &out, &err)
	}
}

func TestShort(t *testing.T) {
	for x, want := range map[float64]string{
		0: "0", 0.4231: "0.423", 4.2: "4.2", 42: "42", 999.4: "999", 999.6: "1k", 4200: "4.2k", 123456: "123k",
		999_600: "1M", 2.234e6: "2.23M", 3e9: "3G",
	} {
		if got := short(x); got != want {
			t.Errorf("short(%v) = %s, want %s", x, got, want)
		}
	}
}

func TestPrintSpeeds(t *testing.T) {
	var out bytes.Buffer
	err := printSpeeds(&out, []bench.Speed{
		{Workers: 1, Took: 2 * time.Second, SeedsPerSecond: 50, EventsPerSecond: 1.5e6, Compression: 1234, AllocsPerEvent: 3.14159, BytesPerEvent: 99.6},
		{Workers: 4, Took: 500 * time.Microsecond},
		{Workers: 8},
	})
	want := `  workers   time  seeds/s  events/s  virtual/real   speedup  allocs/event  bytes/event
        1     2s       50      1.5M        1.23kx     1.00x          3.14          100
        4  500µs        0         0            0x  4000.00x          0.00            0
        8     0s        0         0            0x         -          0.00            0
`
	if err != nil || out.String() != want {
		t.Errorf("%v\n%s", err, out.String())
	}
}
