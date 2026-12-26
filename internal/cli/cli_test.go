package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// dst runs a command line and returns the exit code and what it wrote.
func dst(t *testing.T, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, err bytes.Buffer
	code = Run(context.Background(), targets.All(), args, &out, &err)
	return code, out.String(), err.String()
}

func want(t *testing.T, args []string, code int, text ...string) string {
	t.Helper()
	got, stdout, stderr := dst(t, args...)
	if got != code {
		t.Fatalf("dst %q: exit code %d, want %d\n%s%s", args, got, code, stdout, stderr)
	}
	for _, s := range text {
		if !strings.Contains(stdout+stderr, s) {
			t.Errorf("dst %q does not say %q:\n%s%s", args, s, stdout, stderr)
		}
	}
	return stdout
}

func TestExitCodes(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "missing", "file")
	badPlan := filepath.Join(t.TempDir(), "plan.json")
	if err := os.WriteFile(badPlan, []byte(`{"fault":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		args string
		code int
		text string
	}{
		{"", ExitUsage, "Usage:"},
		{"help", ExitPass, "Usage:"},
		{"--help", ExitPass, "Usage:"},
		{"dance", ExitUsage, `unknown command "dance"`},
		{"run -h", ExitPass, "-check-determinism"},
		{"sweep -h", ExitPass, "-workers"},
		{"replay -h", ExitPass, "-save"},
		{"list -h", ExitPass, "-q"},
		{"shrink -h", ExitPass, "-max-runs"},
		{"view -h", ExitPass, "-timers"},
		{"bench -h", ExitPass, "-rounds"},
		{"bench", ExitUsage, "wants one target, got 0"},
		{"bench atlantis", ExitUsage, `unknown target "atlantis"`},
		{"bench abd -rounds 0", ExitUsage, "must be positive"},
		{"bench abd -workers 1,two", ExitUsage, `"two" is not a number`},
		{"bench abd -workers 0", ExitUsage, "0 workers"},
		{"bench abd -seeds 0", ExitUsage, "no seeds"},
		{"bench abd -max-steps -1", ExitUsage, "cannot be negative"},
		{"bench abd -no-faults -kinds crash", ExitUsage, "exclude each other"},
		{"bench pingpong -seeds 2 -rounds 1 -json " + missing, ExitUsage, "no such file"},
		{"view", ExitUsage, "wants one file, got 0"},
		{"view " + missing, ExitUsage, "no such file"},
		{"view " + badPlan, ExitUsage, "version 0"},
		{"view x -max-steps -1", ExitUsage, "cannot be negative"},
		{"run abd -html " + missing, ExitUsage, "no such file"},
		{"shrink", ExitUsage, "wants one file, got 0"},
		{"shrink " + missing, ExitUsage, "no such file"},
		{"shrink " + badPlan, ExitUsage, "version 0"},
		{"shrink x -max-runs 0", ExitUsage, "must be positive"},
		{"shrink x -seeds -1", ExitUsage, "cannot be negative"},
		{"shrink x -workers -1", ExitUsage, "cannot be negative"},
		{"shrink x -max-steps -1", ExitUsage, "cannot be negative"},
		{"sweep abd -shrink", ExitUsage, "needs -out"},
		{"sweep abd -shrink -check-determinism -out " + t.TempDir(), ExitUsage, "exclude each other"},
		{"run abd -ops 5 -from 2s -skip 1,3", ExitPass, "abd, seed 0, 5 operations from 2s on without 1, 3"},
		{"run abd -skip one", ExitUsage, `"one" is not a number`},
		{"run abd -skip 3,2", ExitUsage, "ascending"},
		{"run abd -ops -1", ExitUsage, "Ops"},
		{"run election -ops 1", ExitUsage, "cannot be limited"},
		{"list abd", ExitUsage, "no argument"},
		{"list -x", ExitUsage, "not defined: -x"},
		{"list -q", ExitPass, "pingpong\n"},
		{"run", ExitUsage, "wants one target, got 0"},
		{"run abd lease", ExitUsage, "wants one target, got 2"},
		{"run atlantis", ExitUsage, `unknown target "atlantis"`},
		{"sweep atlantis", ExitUsage, `unknown target "atlantis"`},
		{"run abd -seed x", ExitUsage, "invalid value"},
		{"run abd -bug none-such", ExitUsage, `no bug "none-such"`},
		{"run abd -kinds flood", ExitUsage, `unknown kind "flood"`},
		{"run wal -kinds partition", ExitPass, "PASS"}, // one node cannot be split
		{"run abd -kinds pause -no-faults", ExitUsage, "exclude each other"},
		{"run abd -max-steps -1", ExitUsage, "cannot be negative"},
		{"sweep abd -max-steps -1", ExitUsage, "cannot be negative"},
		{"run abd -plan " + missing, ExitUsage, "no such file"},
		{"run abd -plan " + badPlan, ExitUsage, "unknown field"},
		{"run abd -save " + missing, ExitUsage, "no such file"},
		{"run abd -trace " + missing, ExitUsage, "no such file"},
		{"run election -history " + filepath.Join(t.TempDir(), "h"), ExitUsage, "records no history"},
		{"replay " + missing, ExitUsage, "no such file"},
		{"replay " + badPlan, ExitUsage, "version 0"},
		{"sweep abd -seeds 0", ExitUsage, "no seeds"},
		{"sweep abd -workers -1", ExitUsage, "negative"},
		{"run pingpong -seed 3", ExitPass, "PASS"},
		{"run -seed 3 pingpong", ExitPass, "pingpong, seed 3"},
		{"run pingpong -no-faults -v", ExitPass, "PASS"},
		{"run pingpong -max-events 10", ExitUnknown, "UNKNOWN"},
		{"run abd -bug small-quorum", ExitFail, "FAIL linearizability"},
		{"sweep pingpong -seeds 5", ExitPass, "5 seeds, 5 passed, 0 failed, 0 unknown"},
		{"sweep pingpong -seeds 5 -max-events 10", ExitUnknown, "5 seeds, 0 passed, 0 failed, 5 unknown"},
		{"sweep abd -bug small-quorum -seeds 5", ExitFail, "5  linearizability (first: seed 0)"},
		{"sweep pingpong -seeds 5 -check-determinism", ExitPass, "5 passed"},
	} {
		want(t, strings.Fields(tt.args), tt.code, tt.text)
	}
}

func TestList(t *testing.T) {
	out := want(t, []string{"list"}, ExitPass)
	for _, tgt := range targets.All() {
		if !strings.Contains(out, tgt.Name+": "+tgt.About) {
			t.Errorf("target %s is missing", tgt.Name)
		}
		for _, b := range tgt.Bugs {
			if !strings.Contains(out, "-bug "+b.Name+" ") || !strings.Contains(out, b.About) {
				t.Errorf("bug %s of %s is missing", b.Name, tgt.Name)
			}
		}
	}
}

// Standard output is the same whatever the number of workers.
func TestSweepOutputDependsOnTheArgumentsOnly(t *testing.T) {
	args := []string{"sweep", "abd", "-bug", "no-write-back", "-seeds", "60", "-show", "4"}
	one := want(t, append(args, "-workers", "1"), ExitFail)
	for _, workers := range []string{"0", "7"} {
		if got := want(t, append(args, "-workers", workers), ExitFail); got != one {
			t.Errorf("%s workers print\n%s\none prints\n%s", workers, got, one)
		}
	}
	if n := strings.Count(one, "\nseed ") + 1; n != 4 {
		t.Errorf("%d failures shown, want 4:\n%s", n, one)
	}
	m := regexp.MustCompile(`and (\d+) more\n.*, (\d+) failed`).FindStringSubmatch(one)
	if m == nil {
		t.Fatalf("no summary:\n%s", one)
	}
	var more, failed int
	if err := errors.Join(json.Unmarshal([]byte(m[1]), &more), json.Unmarshal([]byte(m[2]), &failed)); err != nil || more+4 != failed {
		t.Errorf("%d more and %d failed", more, failed)
	}
}

func TestSweepStops(t *testing.T) {
	out := want(t, []string{"sweep", "abd", "-bug", "small-quorum", "-stop-after", "2", "-seed", "10"}, ExitFail, "2 seeds")
	if !strings.Contains(out, "first: seed 10") {
		t.Errorf("output:\n%s", out)
	}
}

func TestInterruptedSweep(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var out, err bytes.Buffer
	if code := Run(ctx, targets.All(), []string{"sweep", "pingpong"}, &out, &err); code != ExitInterrupted {
		t.Errorf("exit code %d: %s", code, &err)
	}
	if !strings.Contains(err.String(), "interrupted after") || !strings.Contains(out.String(), "pingpong: ") {
		t.Errorf("output %s%s", &out, &err)
	}
}

// What a sweep finds can be replayed, with all files, until the code changes.
func TestSweepSaveReplay(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "deep", "repros")
	want(t, []string{"sweep", "abd", "-bug", "no-write-back", "-seeds", "30", "-out", dir}, ExitFail, "wrote ")
	files, err := filepath.Glob(filepath.Join(dir, "abd-no-write-back-*.json"))
	if err != nil || len(files) != 1 { // one oracle
		t.Fatalf("files %v, %v", files, err)
	}
	file := files[0]
	out := func(name string) string { return filepath.Join(dir, name) }
	want(t, []string{"replay", file, "-v", "-trace", out("t.jsonl"), "-history", out("h.json"), "-save", out("again.json")},
		ExitPass, "FAIL linearizability", "The longest order that is possible", "as expected: fail by linearizability, the same execution")

	first, err1 := os.ReadFile(file)
	again, err2 := os.ReadFile(out("again.json"))
	if err := errors.Join(err1, err2); err != nil || !bytes.Equal(first, again) {
		t.Errorf("saving a replay gives another file: %v", err)
	}
	f, err := os.Open(out("t.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	events, err := trace.Read(f)
	if err := f.Close(); err != nil {
		t.Error(err)
	}
	if err != nil || len(events) == 0 {
		t.Errorf("trace: %d events, %v", len(events), err)
	}
	data, err := os.ReadFile(out("h.json"))
	var h history.History
	if err := errors.Join(err, json.Unmarshal(data, &h)); err != nil || len(h) == 0 {
		t.Errorf("history: %d operations, %v", len(h), err)
	}

	change := func(from, to string) string {
		text := strings.Replace(string(first), from, to, 1)
		if text == string(first) {
			t.Fatalf("no %q in the file", from)
		}
		path := out("changed.json")
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	want(t, []string{"replay", change(`"hash": "`, `"hash": "0`)}, ExitPass, "but it is another execution")
	want(t, []string{"replay", change(`"oracle": "linearizability"`, `"oracle": "panic"`)}, ExitFail, "NOT as expected: fail by panic")
	want(t, []string{"replay", change(`  "bug": "no-write-back",`, ``)}, ExitFail, "PASS", "NOT as expected")
	want(t, []string{"replay", change(`"target": "abd"`, `"target": "atlantis"`)}, ExitUsage, "unknown target")
	want(t, []string{"replay", change(`"target": "abd"`, `"target": "wal"`)}, ExitUsage, "no bug")
}

// A failure can be shrunk while it is found or later, with the same result.
func TestShrink(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	sweep := []string{"sweep", "register", "-bug", "write-behind", "-seeds", "30", "-out", dir, "-shrink"}
	want(t, sweep, ExitFail, "before: ", "after:  1 fault in 1 place", "nothing can be left out any more")
	files, err := filepath.Glob(path("*.min.json"))
	if err != nil || len(files) != 1 {
		t.Fatalf("files %v, %v", files, err)
	}
	small := files[0]
	big := strings.Replace(small, ".min.json", ".json", 1)
	first, err := os.ReadFile(small)
	if err != nil {
		t.Fatal(err)
	}

	out := want(t, []string{"shrink", big, "-v", "-workers", "2"}, ExitPass, " runs: ", "FAIL linearizability", "No order explains", "wrote "+small)
	if strings.Contains(out, " runs: ") {
		t.Errorf("steps on standard output:\n%s", out)
	}
	if again, err := os.ReadFile(small); err != nil || !bytes.Equal(again, first) {
		t.Errorf("another result than that of the sweep, %v:\n%s\n%s", err, again, first)
	}
	want(t, []string{"replay", small}, ExitPass, "the same execution", "operation")
	want(t, []string{"shrink", small, "-out", path("smaller.json")}, ExitPass, "wrote "+path("smaller.json"))
	if again, err := os.ReadFile(path("smaller.json")); err != nil || !bytes.Equal(again, first) {
		t.Errorf("what is minimal became smaller, %v:\n%s\n%s", err, again, first)
	}
	want(t, []string{"shrink", big, "-max-runs", "3", "-out", path("half.json")}, ExitPass, "3 runs, the search was not completed")
	want(t, []string{"replay", path("half.json")}, ExitPass, "the same execution")

	text := strings.Replace(string(first), `"bug": "write-behind",`, ``, 1)
	if err := os.WriteFile(path("fixed.json"), []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	want(t, []string{"shrink", path("fixed.json"), "-out", path("none.json")}, ExitFail, "does not fail as the repro says")
	if _, err := os.Stat(path("none.json")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("a file for no result: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var stdout, stderr bytes.Buffer
	args := []string{"shrink", big, "-out", path("interrupted.json")}
	if code := Run(ctx, targets.All(), args, &stdout, &stderr); code != ExitInterrupted || !strings.Contains(stderr.String(), "interrupted") {
		t.Errorf("exit code %d: %s", code, &stderr)
	}
	want(t, []string{"replay", path("interrupted.json")}, ExitPass, "the same execution")
}

func TestSmallName(t *testing.T) {
	for from, to := range map[string]string{"a.json": "a.min.json", "dir.x/a": "dir.x/a.min", "x/y.min.json": "x/y.min.min.json"} {
		if got := smallName(from); got != to {
			t.Errorf("%s becomes %s, want %s", from, got, to)
		}
	}
}

// A plan can be written by hand.
func TestPlanFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plan.json")
	plan := `{"heal": "10s", "faults": [{"at": "1s", "for": "2s", "crash": [0, 1]}]}`
	if err := os.WriteFile(path, []byte(plan), 0o600); err != nil {
		t.Fatal(err)
	}
	want(t, []string{"run", "abd", "-plan", path, "-v"}, ExitPass, "1s for 2s: crash (n0 n1)", "10s: heal", "PASS")
	want(t, []string{"sweep", "abd", "-plan", path, "-seeds", "5"}, ExitPass, "5 passed")
}

func TestFilesOfFailedRunsAreRemoved(t *testing.T) {
	path := filepath.Join(t.TempDir(), "trace")
	want(t, []string{"run", "abd", "-bug", "none-such", "-trace", path}, ExitUsage)
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the file is still there: %v", err)
	}
}

type fullDisk struct{}

func (fullDisk) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestOutputErrors(t *testing.T) {
	for _, args := range [][]string{{"list"}, {"run", "pingpong"}, {"sweep", "abd", "-bug", "small-quorum", "-seeds", "3"}} {
		var stderr bytes.Buffer
		if code := Run(context.Background(), targets.All(), args, fullDisk{}, &stderr); code != ExitUsage || !strings.Contains(stderr.String(), "disk full") {
			t.Errorf("%v: exit code %d, %s", args, code, &stderr)
		}
	}
}

func TestReproName(t *testing.T) {
	r := target.Report{Target: "abd", Spec: target.Spec{Seed: 7}}
	if got := reproName(&r); got != "abd-7.json" {
		t.Error(got)
	}
}

func TestView(t *testing.T) {
	dir := t.TempDir()
	file := func(name string) string { return filepath.Join(dir, name) }
	read := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(file(name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	want(t, []string{"run", "abd", "-bug", "no-write-back", "-seed", "2", "-save", file("run.json"), "-html", file("direct.html"),
		"-trace", file("t.jsonl"), "-history", file("h.json")}, ExitFail)

	// The page belongs to the run, not to the way in which it was asked for.
	want(t, []string{"view", file("run.json")}, ExitPass, "FAIL linearizability", "the same execution", "wrote "+file("run.html"))
	want(t, []string{"replay", file("run.json"), "-html", file("replay.html"), "-check-determinism"}, ExitPass)
	if page := read("run.html"); page != read("direct.html") || page != read("replay.html") {
		t.Error("run, replay and view write different pages")
	}
	want(t, []string{"view", file("run.json"), "-timers", "-out", file("timers.html")}, ExitPass)
	if strings.Contains(read("run.html"), "\"timer-fire\",\"node\"") || !strings.Contains(read("timers.html"), "\"timer-fire\",\"node\"") {
		t.Error("-timers has no effect")
	}

	// A trace alone has everything but the verdict.
	want(t, []string{"view", file("t.jsonl"), "-history", file("h.json")}, ExitPass, "wrote "+file("t.html"))
	if page := read("t.html"); !strings.Contains(page, "<h1>t.jsonl</h1>") || !strings.Contains(page, `"call":"read(x)"`) || strings.Contains(page, `"outcome":"fail","hash"`) {
		t.Error("the page of the trace is wrong")
	}

	// A run that is no longer what the file expects is still worth a look.
	changed := strings.Replace(read("run.json"), `"seed": "2"`, `"seed": "3"`, 1)
	if err := os.WriteFile(file("changed.json"), []byte(changed), 0o600); err != nil {
		t.Fatal(err)
	}
	want(t, []string{"view", file("changed.json")}, ExitFail, "NOT as expected", "wrote "+file("changed.html"))

	for name, text := range map[string]string{
		"cut.jsonl":   read("t.jsonl")[:5000],
		"later.jsonl": strings.Replace(read("t.jsonl"), `"version":1`, `"version":9`, 1),
		"odd.jsonl": `{"format":"dst-trace","version":1}
{"seq":1,"at":0,"kind":"deliver","node":0,"peer":1,"ref":4}
`,
		"short.jsonl": `{"format":"dst-trace","version":1}
`,
	} {
		if err := os.WriteFile(file(name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct{ args, text string }{
		{"cut.jsonl", "unexpected EOF"},
		{"later.jsonl", "version 9"},
		{"odd.jsonl", "never sent"},
		{"short.jsonl -history " + file("h.json"), "after the end"},
		{"t.jsonl -history " + file("run.json"), "history"},
		{"t.jsonl -history " + file("missing"), "no such file"},
		{"run.json -history " + file("h.json"), "only for a trace"},
		{"run.json -out " + file("run.json"), "would replace"},
	} {
		out := strings.TrimSuffix(strings.Fields(tt.args)[0], ".jsonl") + ".html"
		_ = os.Remove(file(out))
		want(t, strings.Fields("view "+file(tt.args)), ExitUsage, tt.text)
		if _, err := os.Stat(file(out)); err == nil && !strings.Contains(tt.args, "run.json") {
			t.Errorf("dst view %s leaves a page behind", tt.args)
		}
	}
}
