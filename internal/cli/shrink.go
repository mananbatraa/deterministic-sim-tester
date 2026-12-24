package cli

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/shrink"
)

// defaultSeeds is how many other seeds a shrink tries.
const defaultSeeds = 100

func (a *app) shrink(ctx context.Context, args []string) (int, error) {
	fs := a.flags("shrink", "FILE")
	var limits limitFlags
	limits.registerBudgets(fs)
	out := fs.String("out", "", "write the result to this `file` (default: FILE with .min before the extension)")
	maxRuns := fs.Int("max-runs", shrink.DefaultMaxRuns, "how many runs to spend on the search")
	workers := fs.Int("workers", 0, "how many to run at the same time (0: one per core)")
	seeds := fs.Int("seeds", defaultSeeds, "also try the seeds from 0 up to this `number` (0: keep the seed of the file)")
	verbose := fs.Bool("v", false, "show every step")
	path, err := parse(fs, args, "file")
	if err != nil {
		return 0, err
	}
	o, err := limits.options()
	if err != nil {
		return 0, err
	}
	if *maxRuns < 1 || *seeds < 0 || *workers < 0 {
		return 0, errors.New("-max-runs must be positive, -seeds and -workers cannot be negative")
	}
	repro, err := readRepro(path)
	if err != nil {
		return 0, err
	}
	t, err := a.find(repro.Target)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	if *out == "" {
		*out = smallName(path)
	}
	so := shrink.Options{MaxRuns: *maxRuns, Workers: *workers, Seeds: *seeds, Run: o}
	if *verbose {
		so.Progress = func(runs int, size shrink.Size) { a.logf("%6d runs: %v\n", runs, size) }
	}

	start := time.Now()
	res, err := shrink.Run(ctx, t, repro, so)
	interrupted := err != nil && errors.Is(err, ctx.Err())
	switch {
	case errors.Is(err, shrink.ErrDoesNotFail):
		a.logf("dst: %v\n", err)
		return ExitFail, nil
	case err != nil && !interrupted:
		return 0, err
	}
	if err := a.saveShrunk(&res, *out); err != nil {
		return 0, err
	}
	a.report(&res.Report, true)
	a.logf("took %v\n", round(time.Since(start)))
	if interrupted {
		a.logf("interrupted; a longer search can find a smaller run\n")
		return ExitInterrupted, nil
	}
	return ExitPass, nil
}

// smallName returns where the small version of a file goes.
func smallName(path string) string {
	ext := filepath.Ext(path)
	return strings.TrimSuffix(path, ext) + ".min" + ext
}

// saveShrunk writes the result and says how much smaller it is.
func (a *app) saveShrunk(res *shrink.Result, path string) error {
	if err := writeFile(path, res.Repro.Write); err != nil {
		return err
	}
	a.printf("  before: %v\n  after:  %v\n", res.Before, res.After)
	how := "nothing can be left out any more"
	if !res.Minimal {
		how = "the search was not completed"
	}
	a.printf("  %d runs, %s\n  wrote %s\n", res.Runs, how, path)
	return nil
}
