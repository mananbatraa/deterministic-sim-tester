// Package cli is the command line of dst.
//
// What it writes to standard output depends only on the arguments, not on the
// machine or on how many cores it has. Everything else, such as how long it took,
// goes to standard error.
package cli

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/target"
)

// Exit codes.
const (
	// ExitPass: every run passed, a replay did what was expected of it, or a
	// shrink was completed.
	ExitPass = 0
	// ExitFail: a run failed, a replay did something else, or there was no failure
	// to shrink.
	ExitFail = 1
	// ExitUsage: the arguments or files are wrong, or something else kept dst
	// from doing its work.
	ExitUsage = 2
	// ExitUnknown: no run failed, but the outcome of some is not known.
	ExitUnknown = 3
	// ExitInterrupted: a sweep was interrupted, and found nothing until then, or a
	// shrink was interrupted. What it had by then is saved.
	ExitInterrupted = 130
)

const usage = `dst runs distributed systems in a deterministic simulation.

Usage:

  dst list                      show the targets, their planted bugs and the kinds of fault
  dst run    TARGET [flags]     run one seed
  dst sweep  TARGET [flags]     run many seeds on all cores
  dst replay FILE   [flags]     repeat a run from a file written by run -save or sweep -out
  dst shrink FILE   [flags]     find the smallest run that fails like the one in the file
  dst view   FILE   [flags]     make a web page that shows the run in the file, or a trace
  dst bench  TARGET [flags]     measure how fast the simulation runs

"dst COMMAND -h" shows the flags of a command.

Exit codes: 0 all passed (replay: as expected; shrink: done), 1 something failed
(replay: not as expected; shrink: the run does not fail), 2 wrong usage or another error, 3 nothing failed but some outcome is
unknown, 130 interrupted.
`

// app is one invocation.
type app struct {
	targets []target.Target
	out     *bufio.Writer
	err     io.Writer
}

// Run carries out a command and returns the exit code.
func Run(ctx context.Context, targets []target.Target, args []string, stdout, stderr io.Writer) int {
	a := &app{targets: targets, out: bufio.NewWriter(stdout), err: stderr}
	code, err := a.run(ctx, args)
	if e := a.out.Flush(); e != nil && err == nil {
		err = fmt.Errorf("write output: %w", e)
	}
	switch {
	case errors.Is(err, flag.ErrHelp):
		return ExitPass // the flag package has printed the help
	case err != nil:
		a.logf("dst: %v\n", err)
		return ExitUsage
	}
	return code
}

func (a *app) run(ctx context.Context, args []string) (int, error) {
	if len(args) == 0 {
		a.logf("%s", usage)
		return ExitUsage, nil
	}
	switch cmd, rest := args[0], args[1:]; cmd {
	case "help", "-h", "-help", "--help":
		a.printf("%s", usage)
		return ExitPass, nil
	case "list":
		return a.list(rest)
	case "run":
		return a.runSeed(rest)
	case "sweep":
		return a.sweep(ctx, rest)
	case "replay":
		return a.replay(rest)
	case "shrink":
		return a.shrink(ctx, rest)
	case "view":
		return a.view(rest)
	case "bench":
		return a.bench(ctx, rest)
	default:
		return 0, fmt.Errorf("unknown command %q; try \"dst help\"", cmd)
	}
}

// printf writes to standard output. An error shows when the writer is flushed.
func (a *app) printf(format string, args ...any) { _, _ = fmt.Fprintf(a.out, format, args...) }

// logf writes to standard error. If that fails there is nobody left to tell.
func (a *app) logf(format string, args ...any) { _, _ = fmt.Fprintf(a.err, format, args...) }

func (a *app) find(name string) (*target.Target, error) {
	i := slices.IndexFunc(a.targets, func(t target.Target) bool { return t.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("unknown target %q; \"dst list\" shows them all", name)
	}
	return &a.targets[i], nil
}

// flags returns an empty set of flags for a command that takes one argument.
func (a *app) flags(cmd, arg string) *flag.FlagSet {
	fs := flag.NewFlagSet("dst "+cmd, flag.ContinueOnError)
	fs.SetOutput(a.err)
	fs.Usage = func() {
		a.logf("Usage: dst %s %s\n", cmd, strings.TrimSpace(arg+" [flags]"))
		fs.PrintDefaults()
	}
	return fs
}

// parse parses flags that may come before or after the one argument, and
// returns that.
func parse(fs *flag.FlagSet, args []string, what string) (string, error) {
	var found []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return "", err
			}
			return "", errors.New("wrong flags") // the flag package has said which
		}
		if fs.NArg() == 0 {
			break
		}
		found = append(found, fs.Arg(0))
		args = fs.Args()[1:]
	}
	if len(found) != 1 {
		return "", fmt.Errorf("%s wants one %s, got %d", fs.Name(), what, len(found))
	}
	return found[0], nil
}

func (a *app) list(args []string) (int, error) {
	fs := a.flags("list", "")
	quiet := fs.Bool("q", false, "print only the names of the targets")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, err
		}
		return 0, errors.New("wrong flags")
	}
	if fs.NArg() > 0 {
		return 0, fmt.Errorf("dst list takes no argument, got %q", fs.Arg(0))
	}
	if *quiet {
		for _, t := range a.targets {
			a.printf("%s\n", t.Name)
		}
		return ExitPass, nil
	}
	for _, t := range a.targets {
		a.printf("%s: %s\n", t.Name, t.About)
		for _, b := range t.Bugs {
			a.printf("  -bug %-20s %s\n", b.Name, b.About)
		}
	}
	a.printf("\nKinds of fault, for -kinds:\n  %s\n", joinKinds(fault.Kinds()))
	a.printf("Kinds that destroy data silently, and are only used if you ask for them:\n  %s\n", joinKinds(fault.DamagingKinds()))
	a.printf("Kinds that need a program that is made for them, and are only used if you or the target ask for them:\n  %s\n", joinKinds(fault.SpecialKinds()))
	return ExitPass, nil
}

func joinKinds(kinds []fault.Kind) string {
	names := make([]string, len(kinds))
	for i, k := range kinds {
		names[i] = string(k)
	}
	return strings.Join(names, ", ")
}

// exitCode returns the code for a finished run or sweep.
func exitCode(failed, unknown bool) int {
	switch {
	case failed:
		return ExitFail
	case unknown:
		return ExitUnknown
	default:
		return ExitPass
	}
}
