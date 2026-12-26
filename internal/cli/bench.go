package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/bench"
)

// measurement is what bench -json writes.
type measurement struct {
	Target string `json:"target"`
	Bug    string `json:"bug,omitempty"`
	Seed   uint64 `json:"first_seed"`
	Go     string `json:"go"`
	OS     string `json:"os"`
	Arch   string `json:"arch"`
	CPUs   int    `json:"cpus"`
	bench.Result
}

func (a *app) bench(ctx context.Context, args []string) (int, error) {
	fs := a.flags("bench", "TARGET")
	var sel specFlags
	var limits limitFlags
	sel.register(fs, "the first `seed`")
	limits.registerBudgets(fs)
	seeds := fs.Uint64("seeds", 100, "how many seeds to run in every round; take few for targets that run real programs")
	workers := fs.String("workers", "", "compare these `numbers` of runs at the same time, separated by commas (default: 1 and one per core)")
	rounds := fs.Int("rounds", bench.DefaultRounds, "how often to measure; the median counts")
	path := fs.String("json", "", "write the measurements to this `file`")
	name, err := parse(fs, args, "target")
	if err != nil {
		return 0, err
	}
	t, err := a.find(name)
	if err != nil {
		return 0, err
	}
	o := bench.Options{Seeds: *seeds, Rounds: *rounds}
	if o.Spec, err = sel.spec(); err != nil {
		return 0, err
	}
	if o.Run, err = limits.options(); err != nil {
		return 0, err
	}
	if *rounds < 1 {
		return 0, errors.New("-rounds must be positive")
	}
	if *workers != "" {
		for _, text := range strings.Split(*workers, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(text))
			if err != nil {
				return 0, fmt.Errorf("-workers: %q is not a number", text)
			}
			o.Workers = append(o.Workers, n)
		}
	}

	res, err := bench.Run(ctx, t, o)
	switch {
	case errors.Is(err, bench.ErrNotDeterministic):
		a.logf("dst: %v\n", err)
		return ExitFail, nil
	case err != nil && errors.Is(err, ctx.Err()):
		a.logf("interrupted; nothing was measured\n")
		return ExitInterrupted, nil
	case err != nil:
		return 0, err
	}
	w := res.Work
	a.printf("%s: %d seeds from %d, %d failed, %d unknown; %v of virtual time, %d events, digest %s\n",
		describeVersion(t.Name, o.Spec.Bug), w.Seeds, o.Spec.Seed, w.Failed, w.Unknown, round(w.Virtual), w.Events, w.Digest)
	if err := printSpeeds(a.err, res.Speeds); err != nil {
		return 0, err
	}
	if *path != "" {
		m := measurement{
			Target: t.Name, Bug: o.Spec.Bug, Seed: o.Spec.Seed,
			Go: runtime.Version(), OS: runtime.GOOS, Arch: runtime.GOARCH, CPUs: runtime.NumCPU(), Result: res,
		}
		err := writeFile(*path, func(w io.Writer) error {
			enc := json.NewEncoder(w)
			enc.SetIndent("", "  ")
			return enc.Encode(m)
		})
		if err != nil {
			return 0, err
		}
	}
	return ExitPass, nil
}

// printSpeeds writes a table. The speedup is relative to the first row.
func printSpeeds(w io.Writer, speeds []bench.Speed) error {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	_, _ = fmt.Fprintln(tw, "workers\ttime\tseeds/s\tevents/s\tvirtual/real\tspeedup\tallocs/event\tbytes/event\t") // Flush returns errors
	for _, s := range speeds {
		speedup := "-"
		if s.Took > 0 {
			speedup = fmt.Sprintf("%.2fx", speeds[0].Took.Seconds()/s.Took.Seconds())
		}
		_, _ = fmt.Fprintf(tw, "%d\t%v\t%s\t%s\t%sx\t%s\t%.2f\t%.0f\t\n", s.Workers, precise(s.Took),
			short(s.SeedsPerSecond), short(s.EventsPerSecond), short(s.Compression), speedup, s.AllocsPerEvent, s.BytesPerEvent)
	}
	return tw.Flush()
}

// precise shortens a duration that is measured, which may be tiny.
func precise(d time.Duration) time.Duration {
	if d < 10*time.Millisecond {
		return d.Round(time.Microsecond)
	}
	return round(d)
}

// short writes a number with about three digits: 0.42, 4.2, 42, 4,200 as 4.2k, 4.2M.
func short(x float64) string {
	switch {
	case x >= 999.5e6:
		return fmt.Sprintf("%.3gG", x/1e9)
	case x >= 999.5e3:
		return fmt.Sprintf("%.3gM", x/1e6)
	case x >= 999.5:
		return fmt.Sprintf("%.3gk", x/1e3)
	default:
		return fmt.Sprintf("%.3g", x)
	}
}
