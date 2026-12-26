package cli

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
	"github.com/mananbatraa/deterministic-sim-tester/viewer"
)

// specFlags are the flags that select what to run.
type specFlags struct {
	bug      string
	seed     uint64
	plan     string
	kinds    string
	noFaults bool
	load     target.Load
	skip     string
}

func (f *specFlags) register(fs *flag.FlagSet, seedHelp string) {
	fs.StringVar(&f.bug, "bug", "", "run the version with this planted `bug`")
	fs.Uint64Var(&f.seed, "seed", 0, seedHelp)
	fs.StringVar(&f.plan, "plan", "", "take the faults from this JSON `file` instead of drawing them from the seed")
	fs.StringVar(&f.kinds, "kinds", "", "draw faults of all these `kinds`, separated by commas, and of no others")
	fs.BoolVar(&f.noFaults, "no-faults", false, "run without faults (the network of the target can still be a bad one)")
	fs.IntVar(&f.load.Ops, "ops", 0, "end the workload after so many operations (0: the target decides)")
	fs.DurationVar(&f.load.From, "from", 0, "begin the workload at this `time`")
	fs.StringVar(&f.skip, "skip", "", "leave out operations with these `numbers`, from 1, separated by commas")
}

func (f *specFlags) spec() (target.Spec, error) {
	spec := target.Spec{Bug: f.bug, Seed: f.seed}
	set := 0
	if f.plan != "" {
		set++
		data, err := os.ReadFile(f.plan)
		if err != nil {
			return spec, err
		}
		spec.Plan = &fault.Plan{}
		if err := json.Unmarshal(data, spec.Plan); err != nil {
			return spec, fmt.Errorf("%s: %w", f.plan, err)
		}
	}
	if f.kinds != "" {
		set++
		for _, k := range strings.Split(f.kinds, ",") {
			spec.Kinds = append(spec.Kinds, fault.Kind(strings.TrimSpace(k)))
		}
	}
	if f.noFaults {
		set++
		spec.Plan = &fault.Plan{}
	}
	if set > 1 {
		return spec, errors.New("-plan, -kinds and -no-faults exclude each other")
	}
	spec.Load = f.load
	if f.skip != "" {
		for _, text := range strings.Split(f.skip, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(text))
			if err != nil {
				return spec, fmt.Errorf("-skip: %q is not a number", text)
			}
			spec.Load.Skip = append(spec.Load.Skip, n)
		}
	}
	return spec, nil
}

// limitFlags are the flags that control how a run is judged.
type limitFlags struct {
	twice     bool
	maxEvents uint64
	maxSteps  int
}

func (f *limitFlags) register(fs *flag.FlagSet) {
	fs.BoolVar(&f.twice, "check-determinism", false, "run everything twice and fail if there is any difference")
	f.registerBudgets(fs)
}

func (f *limitFlags) registerBudgets(fs *flag.FlagSet) {
	fs.Uint64Var(&f.maxEvents, "max-events", 0, "cut a run off after so many events (0: the target decides)")
	fs.IntVar(&f.maxSteps, "max-steps", 0, "budget of the linearizability check per key (0: the default)")
}

func (f *limitFlags) options() (target.Options, error) {
	if f.maxSteps < 0 {
		return target.Options{}, errors.New("-max-steps cannot be negative")
	}
	return target.Options{CheckDeterminism: f.twice, MaxEvents: f.maxEvents, MaxSteps: f.maxSteps}, nil
}

// outputFlags are the files that a single run can leave behind.
type outputFlags struct {
	trace, history, save string
	html                 string
	timers               bool
	verbose              bool
}

func (f *outputFlags) register(fs *flag.FlagSet) {
	fs.StringVar(&f.trace, "trace", "", "write every event to this `file` as JSON Lines")
	fs.StringVar(&f.history, "history", "", "write what the clients did to this `file` as JSON")
	fs.StringVar(&f.save, "save", "", "write everything that is needed to repeat the run to this `file`")
	fs.StringVar(&f.html, "html", "", "write a page that shows the run to this `file`; see also dst view")
	fs.BoolVar(&f.verbose, "v", false, "show the faults and explain a failure at length")
}

// execute runs one seed, writes the files and prints the report.
func (a *app) execute(t *target.Target, spec target.Spec, o target.Options, f outputFlags) (target.Report, error) {
	var rep target.Report
	var page viewer.Builder
	page.Timers = f.timers
	do := func(sinks ...trace.Sink) (err error) {
		if f.html != "" {
			sinks = append(sinks, &page)
		}
		if len(sinks) > 0 {
			o.Trace = trace.SinkFunc(func(e trace.Event) {
				for _, s := range sinks {
					s.Emit(e)
				}
			})
		}
		rep, err = target.Execute(t, spec, o)
		return err
	}
	var err error
	if f.trace == "" {
		err = do()
	} else {
		err = writeFile(f.trace, func(w io.Writer) error {
			tw := trace.NewWriter(w)
			return errors.Join(do(tw), tw.Flush())
		})
	}
	if err != nil {
		return rep, err
	}
	a.report(&rep, f.verbose)
	if f.history != "" {
		if rep.History == nil {
			return rep, fmt.Errorf("target %s records no history", t.Name)
		}
		if err := writeFile(f.history, func(w io.Writer) error {
			data, err := json.MarshalIndent(rep.History, "", "  ")
			if err != nil {
				return err
			}
			_, err = w.Write(append(data, '\n'))
			return err
		}); err != nil {
			return rep, err
		}
	}
	if f.html != "" {
		m, err := page.Finish(&rep)
		if err != nil {
			return rep, err
		}
		if err := writePage(f.html, m); err != nil {
			return rep, err
		}
	}
	if f.save != "" {
		repro := rep.Repro()
		if err := writeFile(f.save, repro.Write); err != nil {
			return rep, err
		}
	}
	return rep, nil
}

func (a *app) report(r *target.Report, verbose bool) {
	a.printf("%s: %v of virtual time, %d events, hash %v\n", describe(r.Target, &r.Spec), r.Result.Time, r.Result.Events, r.Result.Hash)
	for _, c := range r.Counters {
		a.printf("  %-20s %d\n", c.Name, c.Value)
	}
	if plan := r.Spec.Plan.String(); verbose && plan != "" {
		a.printf("faults:\n%s\n", indent(plan))
	}
	switch r.Outcome {
	case target.Fail:
		a.printf("FAIL %v\n", r.Failure)
		if verbose && r.Failure.Detail != "" {
			a.printf("%s\n", indent(r.Failure.Detail))
		}
	case target.Unknown:
		a.printf("UNKNOWN %s\n", strings.Join(r.Undecided, "; "))
	default:
		a.printf("PASS\n")
	}
}

// describeVersion names a target and its bug, if there is one.
func describeVersion(name, bug string) string {
	if bug == "" {
		return name
	}
	return name + " with bug " + bug
}

// describe names a run.
func describe(name string, s *target.Spec) string {
	name = fmt.Sprintf("%s, seed %d", describeVersion(name, s.Bug), s.Seed)
	if !s.Load.IsZero() {
		name += ", " + s.Load.String()
	}
	return name
}

func indent(s string) string {
	return "  " + strings.ReplaceAll(strings.TrimRight(s, "\n"), "\n", "\n  ")
}

// writeFile creates a file and fills it. A file that is not complete is removed.
func writeFile(path string, fill func(io.Writer) error) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	info, statErr := f.Stat()
	err = errors.Join(statErr, fill(f), f.Close())
	if err != nil && statErr == nil && info.Mode().IsRegular() { // not /dev/stdout
		return errors.Join(err, os.Remove(path))
	}
	return err
}

func (a *app) runSeed(args []string) (int, error) {
	fs := a.flags("run", "TARGET")
	var sel specFlags
	var limits limitFlags
	var files outputFlags
	sel.register(fs, "the `seed` that decides everything")
	limits.register(fs)
	files.register(fs)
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
	rep, err := a.execute(t, spec, o, files)
	if err != nil {
		return 0, err
	}
	return exitCode(rep.Outcome == target.Fail, rep.Outcome == target.Unknown), nil
}

func (a *app) replay(args []string) (int, error) {
	fs := a.flags("replay", "FILE")
	var limits limitFlags
	var files outputFlags
	limits.register(fs)
	files.register(fs)
	path, err := parse(fs, args, "file")
	if err != nil {
		return 0, err
	}
	o, err := limits.options()
	if err != nil {
		return 0, err
	}
	return a.repeat(path, o, files)
}

// repeat carries out the run in a file and compares it with what the file expects.
func (a *app) repeat(path string, o target.Options, files outputFlags) (int, error) {
	repro, err := readRepro(path)
	if err != nil {
		return 0, err
	}
	t, err := a.find(repro.Target)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", path, err)
	}
	rep, err := a.execute(t, repro.Spec, o, files)
	if err != nil {
		return 0, err
	}
	want := string(repro.Expect.Outcome)
	if repro.Expect.Oracle != "" {
		want += " by " + repro.Expect.Oracle
	}
	switch repro.Compare(&rep) {
	case target.MatchExact:
		a.printf("as expected: %s, the same execution\n", want)
	case target.MatchOutcome:
		a.printf("as expected: %s, but it is another execution; the code has changed\n", want)
	default:
		a.printf("NOT as expected: %s\n", want)
		return ExitFail, nil
	}
	return ExitPass, nil
}

func readRepro(path string) (target.Repro, error) {
	f, err := os.Open(path)
	if err != nil {
		return target.Repro{}, err
	}
	r, err := target.ReadRepro(f)
	_ = f.Close() // it was only read
	if err != nil {
		return r, fmt.Errorf("%s: %w", path, err)
	}
	return r, nil
}

// round shortens a duration for people.
func round(d time.Duration) time.Duration {
	if d > time.Minute {
		return d.Round(time.Second)
	}
	return d.Round(time.Millisecond)
}
