package wasm_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/guests"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
	"github.com/mananbatraa/deterministic-sim-tester/wasm"
)

var binary = sync.OnceValues(func() ([]byte, error) {
	return guests.Build(context.Background(), "./testdata/guest")
})

var compiled = sync.OnceValues(func() (*wasm.Module, error) {
	b, err := binary()
	if err != nil {
		return nil, err
	}
	return guests.Compile(b)
})

func module(t testing.TB) *wasm.Module {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a program for wasm")
	}
	m, err := compiled()
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// world is a run with one node, "guest", that runs a program.
type world struct {
	*sim.Sim
	rec trace.Recorder
	id  sim.NodeID
}

func start(t testing.TB, scfg sim.Config, cfg wasm.Config, args ...string) *world {
	t.Helper()
	if cfg.Module == nil {
		cfg.Module = module(t)
	}
	cfg.Args = append([]string{"guest"}, args...)
	f, err := wasm.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	w := &world{}
	scfg.Trace = &w.rec
	if scfg.MaxTime == 0 {
		scfg.MaxTime = time.Hour
	}
	if w.Sim, err = sim.New(scfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	w.id = w.AddNode("guest", f)
	return w
}

func (w *world) guest() *wasm.Guest { return w.Node(w.id).(*wasm.Guest) }

// output returns what the program has printed, line by line.
func (w *world) output() []string {
	var lines []string
	for _, e := range w.rec.Events {
		if e.Kind == trace.KindLog {
			lines = append(lines, e.Detail)
		}
	}
	return lines
}

// run runs a program that must end with code 0, and returns its output.
func run(t *testing.T, seed uint64, args ...string) (*world, []string) {
	t.Helper()
	w := start(t, sim.Config{Seed: seed}, wasm.Config{}, args...)
	res := w.Run()
	if res.Failure != nil {
		t.Fatalf("%v: %v\n%s", args, res.Failure, res.Failure.Stack)
	}
	if code, ok := w.guest().Exited(); !ok || code != 0 || res.Reason != sim.StopIdle {
		t.Fatalf("%v: exit code %d, %v, run ended with %v", args, code, ok, res.Reason)
	}
	return w, w.output()
}

func wantLines(t *testing.T, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("output:\n  %s\nwant:\n  %s", strings.Join(got, "\n  "), strings.Join(want, "\n  "))
	}
}

func TestOutputArgumentsAndEnvironment(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{Env: []string{"NAME=ann", "B="}}, "hello", "a b", "")
	if res := w.Run(); res.Failure != nil || res.Time != 0 {
		t.Fatal(res.Failure, res.Time)
	}
	wantLines(t, w.output(), "hello [a b ] ann 2", "stderr: to stderr", "no newline")
	last := w.rec.Events[len(w.rec.Events)-1]
	if last.Kind != trace.KindGuest || last.Detail != "exited with code 0" || last.Ref != w.guest().Calls() || last.Ref == 0 || last.Digest == 0 {
		t.Errorf("last event = %v", last)
	}
}

func TestLongLinesAreSplit(t *testing.T) {
	_, out := run(t, 1, "longlines")
	x := strings.Repeat("x", 64<<10)
	wantLines(t, out, x, x, x, strings.Repeat("x", 200_000-3*64<<10), strings.Repeat("y", 64<<10), "short")
}

// Time passes only while the program sleeps, and then exactly as long as it asked for.
func TestVirtualTime(t *testing.T) {
	_, out := run(t, 1, "clocks")
	wantLines(t, out, sim.Epoch.UTC().Format(time.RFC3339Nano), "1.5s 1.5s")
	w, out := run(t, 1, "ticker")
	wantLines(t, out, "100ms", "200ms", "300ms", "400ms", "500ms")
	if w.Now() != 500*time.Millisecond {
		t.Errorf("the run took %v", w.Now())
	}
	_, out = run(t, 1, "deadline")
	wantLines(t, out, "context deadline exceeded 250ms")
}

func TestVirtualTimeIsFast(t *testing.T) {
	w := start(t, sim.Config{MaxTime: 10 * time.Hour}, wasm.Config{}, "forever")
	if res := w.Run(); res.Reason != sim.StopMaxTime || res.Time != 10*time.Hour {
		t.Fatal(res.Reason, res.Failure)
	}
	if n := len(w.output()); n != 36001 {
		t.Errorf("%d rounds", n)
	}
}

// The programs whose output depends on the seed, because Go decides something at random
// or because they draw random numbers.
func TestSeedDecides(t *testing.T) {
	for _, name := range []string{"goroutines", "select", "maps", "random"} {
		t.Run(name, func(t *testing.T) {
			outputs, hashes := map[string]bool{}, map[trace.Hash]bool{}
			for seed := range uint64(5) {
				a, outA := run(t, seed, name)
				b, outB := run(t, seed, name)
				if d := trace.Compare(a.rec.Events, b.rec.Events); d != nil || a.Hash() != b.Hash() {
					t.Fatalf("seed %d is not deterministic: %v", seed, d)
				}
				wantLines(t, outA, outB...)
				outputs[strings.Join(outA, "\n")] = true
				hashes[a.Hash()] = true
			}
			if len(outputs) != 5 || len(hashes) != 5 {
				t.Errorf("5 seeds gave %d outputs and %d executions", len(outputs), len(hashes))
			}
		})
	}
}

// Everything else is deterministic, too, including the garbage collector.
func TestEveryProgramIsDeterministic(t *testing.T) {
	for _, args := range [][]string{
		{"hello"}, {"clocks"}, {"ticker"}, {"deadline"}, {"garbage"}, {"panic"}, {"panic-value"}, {"exit"},
		{"deadlock"}, {"files"}, {"polls"}, {"stack"}, {"assert"},
	} {
		t.Run(args[0], func(t *testing.T) {
			t.Parallel()
			var first *world
			for i := range 3 {
				w := start(t, sim.Config{Seed: 7}, wasm.Config{}, args...)
				w.Run()
				if i == 0 {
					first = w
				} else if d := trace.Compare(first.rec.Events, w.rec.Events); d != nil || w.Hash() != first.Hash() {
					t.Fatal(d)
				}
			}
		})
	}
}

func TestGarbageCollectorRuns(t *testing.T) {
	_, out := run(t, 1, "garbage")
	if len(out) != 2 || out[0] != "collected true kept 20" {
		t.Error(out)
	}
}

// Machine code and the interpreter must agree on every event.
func TestInterpreterGivesTheSameTrace(t *testing.T) {
	module(t)
	b, err := binary()
	if err != nil {
		t.Fatal(err)
	}
	slow, err := wasm.Compile(b, wasm.Options{Interpret: true})
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := slow.Close(); err != nil {
			t.Error(err)
		}
	}()
	for _, name := range []string{"goroutines", "select", "maps", "random", "panic", "polls"} {
		a := start(t, sim.Config{Seed: 3}, wasm.Config{}, name)
		z := start(t, sim.Config{Seed: 3}, wasm.Config{Module: slow}, name)
		a.Run()
		z.Run()
		if d := trace.Compare(a.rec.Events, z.rec.Events); d != nil || a.Hash() != z.Hash() {
			t.Errorf("%s: %v", name, d)
		}
		z.Close()
	}
}

func TestInstancesRunInParallel(t *testing.T) {
	want := map[uint64]trace.Hash{}
	for seed := range uint64(4) {
		w, _ := run(t, seed, "goroutines")
		want[seed] = w.Hash()
	}
	for i := range uint64(16) {
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			t.Parallel()
			if w, _ := run(t, i%4, "goroutines"); w.Hash() != want[i%4] {
				t.Error("another execution")
			}
		})
	}
}

func TestFailures(t *testing.T) {
	for _, tt := range []struct {
		args  []string
		kind  sim.FailureKind
		msg   string // is contained in it
		stack string
		at    time.Duration
	}{
		{[]string{"panic"}, sim.FailPanic, "panic: assignment to entry in nil map", "goroutine 1 [running]", 0},
		{[]string{"panic-value"}, sim.FailPanic, "panic: ", "main.init", time.Second},
		{[]string{"exit"}, sim.FailExit, "exited with code 3", "", 0},
		{[]string{"exit-2"}, sim.FailExit, "exited with code 2", "", 0},
		{[]string{"exit-neg"}, sim.FailExit, "exited with code -1", "", 0},
		{[]string{"nothing"}, sim.FailExit, "exited with code 1", "no program", 0},
		{[]string{"deadlock"}, sim.FailDeadlock, "all goroutines are asleep - deadlock!", "goroutine 1", time.Second},
		{[]string{"goexit"}, sim.FailDeadlock, "main called runtime.Goexit", "", 0},
		{[]string{"spin"}, sim.FailLivelock, "50000 host calls without going to sleep", "", 0},
		{[]string{"memory"}, sim.FailPanic, "out of memory", "", 0},
		{[]string{"stack"}, sim.FailPanic, "stack overflow", "", 0}, // found by Go, or first by the interpreter
		{[]string{"trap"}, sim.FailPanic, "", "", 0},
		{[]string{"unsupported"}, sim.FailMisuse, "fd_advise, which is not simulated", "", 0},
		{[]string{"create"}, sim.FailMisuse, "wants to create /x, but it has no files", "", 0},
		{[]string{"assert"}, sim.FailAssertion, "1 is not 2", "", time.Second},
	} {
		t.Run(tt.args[0], func(t *testing.T) {
			t.Parallel()
			w := start(t, sim.Config{}, wasm.Config{MaxCalls: 50_000}, tt.args...)
			f := w.Run().Failure
			if f == nil {
				t.Fatalf("no failure; output %q", w.output())
			}
			// The Go runtime sleeps a little before it gives up.
			if f.Kind != tt.kind || !strings.Contains(f.Msg, tt.msg) || f.At < tt.at || f.At > tt.at+10*time.Millisecond || f.Node != w.id {
				t.Errorf("failure = %v", f)
			}
			if strings.Contains(f.Msg, "\n") || !strings.Contains(f.Stack, tt.stack) {
				t.Errorf("message %q, stack %q", f.Msg, f.Stack)
			}
		})
	}
}

// A loop that never calls the host is stopped by the count of its steps, at the same place on every machine.
func TestAnEndlessLoopIsALivelock(t *testing.T) {
	var hashes []trace.Hash
	for range 2 {
		w := start(t, sim.Config{}, wasm.Config{MaxSteps: 5_000_000}, "loop")
		res := w.Run()
		f := res.Failure
		if f == nil || f.Kind != sim.FailLivelock || f.At != time.Second || !strings.Contains(f.Msg, "5000000 steps") || !strings.Contains(f.Stack, "stack trace") {
			t.Fatal(f)
		}
		hashes = append(hashes, res.Hash)
	}
	if hashes[0] != hashes[1] {
		t.Error("it was not stopped at the same place")
	}
}

// The limit is for one burst of work and not for the whole life: twice as much work is done in
// a hundred bursts.
func TestStepsStartAgainAfterEverySleep(t *testing.T) {
	const steps = 400_000 // about 20 times what the start of a program takes
	w := start(t, sim.Config{MaxTime: 10_000 * time.Second}, wasm.Config{MaxSteps: steps}, "forever")
	if res := w.Run(); res.Failure != nil {
		t.Fatal(res.Failure)
	}
	w = start(t, sim.Config{MaxTime: 10_000 * time.Second}, wasm.Config{MaxSteps: 100}, "forever")
	if f := w.Run().Failure; f == nil || f.Kind != sim.FailLivelock || f.At != 0 {
		t.Errorf("100 steps are enough to start a program: %v", f)
	}
}

func TestFilesAreClosed(t *testing.T) {
	_, out := run(t, 1, "files")
	wantLines(t, out, "open /etc/passwd: No such file or directory", "stat /etc: No such file or directory",
		"unknown time zone Europe/Vienna", "0 EOF", "true <nil>", "true", "close nine: Bad file number")
}

func TestBadPointersAreRefused(t *testing.T) {
	_, out := run(t, 1, "badpointers")
	wantLines(t, out, "21", "21", "21", "28") // EFAULT three times, EINVAL
}

func TestPollOneoff(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{}, "polls")
	w.Run()
	if _, ok := w.guest().Exited(); ok {
		t.Error("the last call did not wait")
	}
	post(w, time.Hour/2, "frame")
	mustEnd(t, w, time.Hour/2)
	wantLines(t, w.output(),
		"0 [2/0/0/0 3/0/0/0] 20ms",
		"0 [4/0/0/0] 70ms",
		"0 [5/0/0/0] 70ms", // a deadline in the past
		"0 [6/0/0/0] 100ms",
		"0 [7/1/0/1 8/2/0/0 9/1/8/0] 100ms",
		"28 [] 100ms", // no such clock
		"28 [] 100ms", // no such event
		"0 [13/1/0/0] 30m0s",
	)
}

func post(w *world, at time.Duration, frame string) {
	w.Invoke(at, w.id, "post", func(ctx sim.Context, n sim.Node) { n.(*wasm.Guest).Post(ctx, []byte(frame)) })
}

// A frame ends the sleep of the program early, and its timers go on as if nothing had
// happened.
func TestFramesWakeTheProgram(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{}, "echo")
	post(w, 300*time.Millisecond, "one")
	post(w, 300*time.Millisecond, "")
	post(w, 800*time.Millisecond, strings.Repeat("long", 3000))
	post(w, 900*time.Millisecond, "quit")
	post(w, time.Second, "nobody hears this")
	if res := w.Run(); res.Failure != nil {
		t.Fatal(res.Failure, res.Failure.Stack)
	}
	out := w.output()
	wantLines(t, out,
		`got "one" at 300ms`, `got "" at 300ms`, `tick 400ms`,
		fmt.Sprintf("got %q at 800ms", strings.Repeat("long", 3000)), `tick 800ms`, `got "quit" at 900ms`)
}

func TestFramesWaitForAProgramThatIsBusy(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{}, "busy")
	post(w, 100*time.Millisecond, "a")
	post(w, 200*time.Millisecond, "b")
	post(w, 2*time.Second, "c")
	mustEnd(t, w, 2*time.Second)
	wantLines(t, w.output(), `"a"`, `"b"`, `"c"`)
	wantLines(t, w.bursts(), "sleeps until 1s", "waits for a message", "exited with code 0")
}

func mustEnd(t *testing.T, w *world, at time.Duration) {
	t.Helper()
	res := w.Run()
	if res.Failure != nil {
		t.Fatal(res.Failure, res.Failure.Stack)
	}
	if _, ok := w.guest().Exited(); !ok || res.Time != at {
		t.Fatalf("exited: %v, at %v, want %v", ok, res.Time, at)
	}
}

// Only a program that waits for nothing but itself is deadlocked. One that waits for a
// message is idle.
func TestWaitingForAMessageIsNoDeadlock(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{}, "recv")
	if res := w.Run(); res.Reason != sim.StopIdle || res.Failure != nil {
		t.Fatal(res.Reason, res.Failure)
	}
	if _, ok := w.guest().Exited(); ok {
		t.Fatal("the program has ended")
	}
	last := w.rec.Events[len(w.rec.Events)-1]
	if last.Kind != trace.KindGuest || last.Detail != "waits for a message" {
		t.Errorf("last event = %v", last)
	}
	post(w, time.Second, "at last")
	mustEnd(t, w, time.Second)
	wantLines(t, w.output(), `"at last"`)
}

func TestMessagesBetweenGuests(t *testing.T) {
	cfg := wasm.Config{Receive: func(ctx sim.Context, g *wasm.Guest, from sim.NodeID, msg sim.Message) {
		g.Post(ctx, fmt.Appendf(nil, "%v: %v", from, msg))
	}}
	w := start(t, sim.Config{Network: sim.UniformLatency(5*time.Millisecond, 5*time.Millisecond)}, cfg, "recv")
	w.AddNode("sender", func(sim.NodeID) sim.Node { return &sender{to: w.id} })
	mustEnd(t, w, 5*time.Millisecond)
	wantLines(t, w.output(), `"n1: hi"`)
}

func TestAMessageWithoutReceiveFails(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{}, "recv")
	w.AddNode("sender", func(sim.NodeID) sim.Node { return &sender{to: w.id} })
	if f := w.Run().Failure; f == nil || !strings.Contains(f.Msg, "no Receive") {
		t.Fatal(f)
	}
}

type sender struct{ to sim.NodeID }

func (s *sender) Start(ctx sim.Context)                        { ctx.Send(s.to, "hi") }
func (s *sender) Receive(sim.Context, sim.NodeID, sim.Message) {}
func (s *sender) Timer(sim.Context, sim.TimerID, string)       {}

func TestHostCalls(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{Calls: map[string]wasm.Call{
		"upper": func(_ sim.Context, _ *wasm.Guest, req []byte) ([]byte, error) {
			return []byte(strings.ToUpper(string(req))), nil
		},
		"refuse": func(sim.Context, *wasm.Guest, []byte) ([]byte, error) { return []byte("lost"), errors.New("no") },
	}}, "calls")
	mustEnd(t, w, 0)
	wantLines(t, w.output(), `"TEXT" <nil>`, `"" <nil>`, `"" no`, `the host does not offer "missing": unsupported operation`)
}

// A frame that is posted during a host call is there when the program looks next.
func TestBuggify(t *testing.T) {
	hits := func(b *sim.Buggify) int {
		w := start(t, sim.Config{Seed: 1}, wasm.Config{}, "buggify")
		if b != nil {
			if err := w.EnableBuggify(*b); err != nil {
				t.Fatal(err)
			}
		}
		if res := w.Run(); res.Failure != nil {
			t.Fatal(res.Failure)
		}
		return strings.Count(strings.Join(w.output(), ""), "x")
	}
	if n := hits(nil); n != 0 {
		t.Errorf("%d rare paths although nobody turned them on", n)
	}
	if n := hits(&sim.Buggify{Fire: 1, Only: []string{"other"}}); n != 0 {
		t.Errorf("%d rare paths at a place that is not active", n)
	}
	if n := hits(&sim.Buggify{Fire: 0.25, Only: []string{"rare"}}); n < 200 || n > 300 {
		t.Errorf("%d rare paths of 1000, want about 250", n)
	}
}

func TestPostDuringAHostCall(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{Calls: map[string]wasm.Call{
		"upper": func(ctx sim.Context, g *wasm.Guest, _ []byte) ([]byte, error) {
			g.Post(ctx, []byte("frame"))
			return nil, nil
		},
	}}, "calls")
	mustEnd(t, w, 0)
}

// The memory for an answer is allocated between two imports, and that can let another goroutine run, whose
// own call would replace the answer.
func TestHostCallsOfManyGoroutines(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{Calls: map[string]wasm.Call{
		"repeat": func(_ sim.Context, _ *wasm.Guest, req []byte) ([]byte, error) { return bytes.Repeat(req, 50_000), nil },
	}}, "calls-at-once")
	mustEnd(t, w, 0)
	wantLines(t, w.output(), "done")
}

func TestAPanicInAHostCallFailsTheRun(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{Calls: map[string]wasm.Call{
		"bad": func(sim.Context, *wasm.Guest, []byte) ([]byte, error) { panic("harness bug") },
	}}, "call", "bad")
	f := w.Run().Failure
	if f == nil || f.Kind != sim.FailPanic || !strings.HasPrefix(f.Msg, "harness bug") {
		t.Fatal(f)
	}
}

// A node that crashes in the middle of a host call does nothing more.
func TestCrashDuringAHostCall(t *testing.T) {
	var w *world
	boots := 0
	w = start(t, sim.Config{}, wasm.Config{Calls: map[string]wasm.Call{
		"crash": func(sim.Context, *wasm.Guest, []byte) ([]byte, error) {
			if boots++; boots == 1 {
				w.Crash(w.id)
			}
			return nil, nil
		},
	}}, "call", "crash")
	if res := w.Run(); res.Failure != nil || w.Status(w.id) != sim.StatusDown || len(w.output()) != 0 {
		t.Fatal(res.Failure, w.Status(w.id), w.output())
	}
	w.Restart(w.id)
	mustEnd(t, w, 0)
	wantLines(t, w.output(), "after the call")
}

// Its host calls do not reach the harness any more, either.
func TestNoHostCallsAfterACrash(t *testing.T) {
	var w *world
	calls := 0
	w = start(t, sim.Config{}, wasm.Config{Calls: map[string]wasm.Call{
		"keep": func(sim.Context, *wasm.Guest, []byte) ([]byte, error) {
			calls++
			w.Crash(w.id)
			return nil, nil
		},
	}}, "reuse")
	if res := w.Run(); res.Failure != nil || calls != 1 {
		t.Errorf("%d calls, failure %v", calls, res.Failure)
	}
}

// The memory of a program does not survive a crash, and every life has its own luck.
func TestCrashAndRestart(t *testing.T) {
	w := start(t, sim.Config{MaxTime: 8500 * time.Millisecond}, wasm.Config{}, "forever")
	w.At(2500*time.Millisecond, "crash", func() { w.Crash(w.id) })
	w.At(5*time.Second, "restart", func() { w.Restart(w.id) })
	w.At(6500*time.Millisecond, "kill", func() { w.Kill(w.id) })
	w.At(6500*time.Millisecond, "restart", func() { w.Restart(w.id) })
	if res := w.Run(); res.Failure != nil {
		t.Fatal(res.Failure)
	}
	wantLines(t, w.output(), "round 0", "round 1", "round 2", "round 0", "round 1", "round 0", "round 1", "round 2")

	w = start(t, sim.Config{}, wasm.Config{}, "random")
	w.At(time.Second, "crash", func() { w.Crash(w.id); w.Restart(w.id) })
	w.Run()
	if out := w.output(); len(out) != 2 || out[0] == out[1] {
		t.Errorf("two lives printed %q", out)
	}
}

// A program that has not asked for it ends without warning, and one that has decides for itself.
func TestTerminate(t *testing.T) {
	stop := func(w *world, at time.Duration) { w.At(at, "stop", func() { w.Terminate(w.id) }) }

	w := start(t, sim.Config{MaxTime: 5500 * time.Millisecond}, wasm.Config{}, "forever")
	stop(w, 2500*time.Millisecond)
	if res := w.Run(); res.Failure != nil || w.Status(w.id) != sim.StatusDown {
		t.Fatal(res.Failure, w.Status(w.id))
	}
	wantLines(t, w.output(), "round 0", "round 1", "round 2")

	w = start(t, sim.Config{}, wasm.Config{}, "polite")
	stop(w, 2500*time.Millisecond)
	stop(w, 2600*time.Millisecond) // a second request changes nothing
	stop(w, time.Minute)           // and neither does one after the end
	if res := w.Run(); res.Failure != nil || w.Status(w.id) != sim.StatusUp {
		t.Fatal(res.Failure, w.Status(w.id))
	}
	if code, ok := w.guest().Exited(); !ok || code != 0 {
		t.Errorf("exit code %d, %v", code, ok)
	}
	wantLines(t, w.output(), "ready", "asked after 2.5s", "done after 3.5s")
}

func TestPause(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{}, "ticker")
	w.At(150*time.Millisecond, "pause", func() { w.Pause(w.id) })
	w.At(450*time.Millisecond, "resume", func() { w.Resume(w.id) })
	if res := w.Run(); res.Failure != nil {
		t.Fatal(res.Failure)
	}
	// The tick that came due during the pause is late, and those after it are lost, as
	// with a real ticker.
	wantLines(t, w.output(), "100ms", "200ms", "500ms", "600ms", "700ms")
	if w.Now() != 700*time.Millisecond {
		t.Errorf("the run took %v", w.Now())
	}
}

// The program sees the clocks of its node and not true time.
func TestClockFaults(t *testing.T) {
	clocks, err := clock.New(clock.Config{Fixed: []clock.Setting{{Drift: 500_000_000}}})
	if err != nil {
		t.Fatal(err)
	}
	w := start(t, sim.Config{Clock: clocks}, wasm.Config{}, "clocks")
	mustEnd(t, w, time.Second) // for the program, 1.5 s
	if out := w.output(); len(out) != 2 || out[1] != "1.5s 1.5s" {
		t.Error(out)
	}
}

// Every run must give back its coroutine, or a sweep over many seeds would run out of
// memory.
func TestCloseFreesThePrograms(t *testing.T) {
	module(t)
	before := runtime.NumGoroutine()
	for range 20 {
		w := start(t, sim.Config{MaxTime: 10 * time.Second}, wasm.Config{}, "forever")
		w.At(1500*time.Millisecond, "crash", func() { w.Crash(w.id); w.Restart(w.id) })
		w.Run()
		w.Close()
		w.Close()
	}
	for range 100 {
		if runtime.NumGoroutine() <= before {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("%d goroutines, %d before", runtime.NumGoroutine(), before)
}

func TestNewChecksItsConfig(t *testing.T) {
	m := module(t)
	for _, cfg := range []wasm.Config{
		{}, {Module: m, Args: []string{"a\x00"}}, {Module: m, Env: []string{"A=\x00"}},
	} {
		if _, err := wasm.New(cfg); err == nil {
			t.Errorf("%+v was accepted", cfg)
		}
	}
}

func TestTheEventsSayWhatTheProgramWaitsFor(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{}, "echo")
	post(w, 100*time.Millisecond, "quit")
	mustEnd(t, w, 100*time.Millisecond) // the timer is gone
	wantLines(t, w.bursts(), "waits for a message or until 400ms", "exited with code 0")
}

// bursts returns how each burst of work of the program ended.
func (w *world) bursts() []string {
	var out []string
	for _, e := range w.rec.Events {
		if e.Kind == trace.KindGuest {
			out = append(out, e.Detail)
		}
	}
	return out
}

// What the program is told is part of the trace even if it never shows it.
func TestTheDigestCoversTheAnswers(t *testing.T) {
	digests := func(scfg sim.Config, name string) []uint64 {
		w := start(t, scfg, wasm.Config{}, name)
		w.Run()
		var out []uint64
		for _, e := range w.rec.Events {
			if e.Kind == trace.KindGuest {
				out = append(out, e.Digest)
			}
		}
		return out
	}
	a, b := digests(sim.Config{Seed: 1}, "hello"), digests(sim.Config{Seed: 2}, "hello")
	if len(a) != 1 || len(b) != 1 || a[0] == b[0] {
		t.Errorf("random numbers: %x and %x", a, b)
	}
	clocks, err := clock.New(clock.Config{Fixed: []clock.Setting{{Offset: time.Second}}})
	if err != nil {
		t.Fatal(err)
	}
	a, b = digests(sim.Config{}, "ticker"), digests(sim.Config{Clock: clocks}, "ticker")
	if len(a) != 6 || len(b) != 6 || a[5] == b[5] {
		t.Errorf("wall clocks: %x and %x", a, b)
	}
}

// The budget is for one burst of work.
func TestCallsAreCountedFromSleepToSleep(t *testing.T) {
	w := start(t, sim.Config{MaxTime: 1000 * time.Second}, wasm.Config{MaxCalls: 2000}, "forever")
	if res := w.Run(); res.Failure != nil || w.guest().Calls() < 5000 {
		t.Fatal(res.Failure, w.guest().Calls())
	}
	w = start(t, sim.Config{}, wasm.Config{MaxCalls: 2000}, "spin")
	if w.Run(); w.guest().Calls() != 2001 {
		t.Errorf("stopped at call %d", w.guest().Calls())
	}
}

func TestARequestBelongsToTheHandler(t *testing.T) {
	var kept [][]byte
	w := start(t, sim.Config{}, wasm.Config{Calls: map[string]wasm.Call{
		"keep": func(_ sim.Context, _ *wasm.Guest, req []byte) ([]byte, error) {
			kept = append(kept, req)
			return nil, nil
		},
	}}, "reuse")
	mustEnd(t, w, 0)
	if len(kept) != 2 || string(kept[0]) != "one" || string(kept[1]) != "two" {
		t.Errorf("%q", kept)
	}
}

// A host call may set timers of its own. They are not for the program.
func TestForeignTimersDoNotWakeTheProgram(t *testing.T) {
	w := start(t, sim.Config{}, wasm.Config{Calls: map[string]wasm.Call{
		"timer": func(ctx sim.Context, _ *wasm.Guest, _ []byte) ([]byte, error) {
			ctx.SetTimer(100*time.Millisecond, "mine")
			return nil, nil
		},
	}}, "call-sleep", "timer")
	mustEnd(t, w, time.Second)
	wantLines(t, w.bursts(), "sleeps until 1s", "exited with code 0")
}
