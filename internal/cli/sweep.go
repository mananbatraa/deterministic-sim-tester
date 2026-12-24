package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/shrink"
	"github.com/mananbatraa/deterministic-sim-tester/sweep"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

func (a *app) sweep(ctx context.Context, args []string) (int, error) {
	fs := a.flags("sweep", "TARGET")
	var sel specFlags
	var limits limitFlags
	sel.register(fs, "the first `seed`")
	limits.register(fs)
	seeds := fs.Uint64("seeds", 1000, "how many seeds to run")
	workers := fs.Int("workers", 0, "how many to run at the same time (0: one per core)")
	stopAfter := fs.Int("stop-after", 0, "stop after so many failures (0: never)")
	show := fs.Int("show", 10, "print so many failures and unknown outcomes")
	dir := fs.String("out", "", "write the first failure of each oracle to a file in this `directory`, for replay")
	small := fs.Bool("shrink", false, "with -out: also shrink these failures and write the small ones")
	name, err := parse(fs, args, "target")
	if err != nil {
		return 0, err
	}
	t, err := a.find(name)
	if err != nil {
		return 0, err
	}
	spec, err := sel.spec()
	if err != nil {
		return 0, err
	}
	o, err := limits.options()
	if err != nil {
		return 0, err
	}
	if *small && *dir == "" {
		return 0, errors.New("-shrink needs -out")
	}
	if *small && o.CheckDeterminism {
		return 0, errors.New("-shrink and -check-determinism exclude each other")
	}
	if *dir != "" {
		if err := os.MkdirAll(*dir, 0o755); err != nil {
			return 0, err
		}
	}

	start := time.Now()
	shown, hidden := 0, 0
	saved := map[string]bool{} // by oracle
	sum, err := sweep.Run(ctx, t, sweep.Options{
		Spec: spec, Seeds: *seeds, Workers: *workers, StopAfter: *stopAfter, Run: o,
	}, func(r *target.Report) error {
		if r.Outcome == target.Pass {
			return nil
		}
		if shown < *show {
			shown++
			a.printf("seed %d: ", r.Spec.Seed)
			if r.Failure != nil {
				a.printf("FAIL %v\n", r.Failure)
			} else {
				a.printf("UNKNOWN %s\n", r.Undecided[0])
			}
		} else {
			hidden++
		}
		if r.Failure != nil && *dir != "" && !saved[r.Failure.Oracle] {
			saved[r.Failure.Oracle] = true
			path := filepath.Join(*dir, reproName(r))
			repro := r.Repro()
			if err := writeFile(path, repro.Write); err != nil {
				return err
			}
			a.printf("  wrote %s\n", path)
			if *small {
				res, err := shrink.Run(ctx, t, repro, shrink.Options{Workers: *workers, Seeds: defaultSeeds, Run: o})
				if err != nil {
					return err
				}
				if err := a.saveShrunk(&res, smallName(path)); err != nil {
					return err
				}
			}
		}
		return a.out.Flush() // show it while the sweep goes on
	})
	interrupted := err != nil && errors.Is(err, ctx.Err())
	if err != nil && !interrupted {
		return 0, err
	}

	if hidden > 0 {
		a.printf("... and %d more\n", hidden)
	}
	what := t.Name
	if spec.Bug != "" {
		what += " with bug " + spec.Bug
	}
	a.printf("%s: %d seeds, %d passed, %d failed, %d unknown; %v of virtual time, %d events\n",
		what, sum.Seeds, sum.Passed, sum.Failed, sum.Unknown, round(sum.Virtual), sum.Events)
	for _, c := range sum.Oracles {
		a.printf("  %6d  %s (first: seed %d)\n", c.Count, c.Oracle, c.First)
	}
	if took := time.Since(start); took > 0 {
		a.logf("took %v, %.0f times faster than real time\n", round(took), sum.Virtual.Seconds()/took.Seconds())
	}
	if interrupted {
		a.logf("interrupted after %d of %d seeds\n", sum.Seeds, *seeds)
		if sum.Failed == 0 {
			return ExitInterrupted, nil
		}
	}
	return exitCode(sum.Failed > 0, sum.Unknown > 0), nil
}

// reproName returns the file name for a failure.
func reproName(r *target.Report) string {
	name := r.Target
	if r.Spec.Bug != "" {
		name += "-" + r.Spec.Bug
	}
	return name + "-" + strconv.FormatUint(r.Spec.Seed, 10) + ".json"
}
