package wasm

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"iter"
	"maps"
	"math"
	"math/bits"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
	"github.com/tetratelabs/wazero/experimental"
	"github.com/tetratelabs/wazero/sys"

	"github.com/mananbatraa/deterministic-sim-tester/internal/canon"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// Default budgets.
const (
	// DefaultMaxCalls bounds the host calls between two sleeps if Config sets no
	// limit.
	DefaultMaxCalls = 1_000_000
	// DefaultMaxSteps bounds the steps between two sleeps if Config sets no limit. That is
	// a few seconds of work.
	DefaultMaxSteps = 2_000_000_000
)

const (
	never = time.Duration(math.MaxInt64)

	maxLine   = 64 << 10 // a longer line is split
	maxStderr = 64 << 10 // how much is kept to explain a failure

	wakeTag = "wake"
)

// Call is a function that the harness offers to the program. It runs as part of a
// callback of the node, so ctx is valid until it returns, and takes no virtual time.
// To answer later, return at once and [Guest.Post] the result. The program sees the
// text of an error, which must not differ between equal runs.
type Call func(ctx sim.Context, g *Guest, req []byte) ([]byte, error)

// Extension offers something to the program of a node, such as connections. There is a
// new one for every run of the program. Its methods run in callbacks of the node.
type Extension interface {
	// Calls returns more host calls, which must not depend on the state.
	Calls() map[string]Call
	// Receive handles a message, or reports false if it is not for the extension.
	Receive(ctx sim.Context, g *Guest, from sim.NodeID, msg sim.Message) bool
	// Timer handles a timer that the extension has set, or reports false if it is not
	// one of those.
	Timer(ctx sim.Context, g *Guest, id sim.TimerID) bool
	// Exited is called when the program has ended by itself. The node goes on without
	// it, and so does the extension.
	Exited(ctx sim.Context)
}

// Channel says who in the program a frame of the inbox is for.
type Channel byte

// Channels.
const (
	// Harness is for frames of [Guest.Post].
	Harness Channel = iota
	// Connections is for package bridge.
	Connections
	// Signals is for guest.Terminated.
	Signals
)

// Config describes the program that runs on a node.
type Config struct {
	// Module is the program.
	Module *Module
	// Args are the arguments of the program, beginning with its name.
	Args []string
	// Env is its environment, as KEY=value.
	Env []string
	// Calls are the host calls that the program may use, by name.
	Calls map[string]Call
	// Dir is the path of the directory in which the program finds the files of the
	// node's disk, such as "/data". The program uses them with package os, and the run
	// needs Config.Disk of package sim. Empty means that there are no files.
	Dir string
	// Extensions make parts of the harness that have state of their own in every run of
	// the program, such as connections. Each function is called at every boot.
	Extensions []func() Extension
	// Receive handles the messages that other nodes send to this one and that no
	// extension takes, usually by passing them on with [Guest.Post]. Without it, such a
	// message fails the run.
	Receive func(ctx sim.Context, g *Guest, from sim.NodeID, msg sim.Message)
	// MaxCalls is how many host calls the program may make without going to sleep.
	// A program that needs more is taken to spin, which fails the run
	// (sim.FailLivelock). Zero means DefaultMaxCalls.
	MaxCalls uint64
	// MaxSteps is how many steps the program may compute without going to sleep. It stops
	// loops that do not even call the host, which fails the run in the same way. A step is one
	// round of a loop or one call of a function that calls others, so that the limit does
	// not depend on the machine. Zero means DefaultMaxSteps.
	MaxSteps uint64
}

// New returns a factory that starts the program at every boot of a node.
func New(cfg Config) (sim.Factory, error) {
	if cfg.Module == nil {
		return nil, errors.New("wasm: Config.Module is missing")
	}
	for _, s := range append(append([]string{}, cfg.Args...), cfg.Env...) {
		if strings.ContainsRune(s, 0) {
			return nil, fmt.Errorf("wasm: the argument or variable %q contains a zero byte", s)
		}
	}
	if cfg.Dir != "" && (!path.IsAbs(cfg.Dir) || path.Clean(cfg.Dir) != cfg.Dir) {
		return nil, fmt.Errorf("wasm: Config.Dir is %q, which is not a clean absolute path", cfg.Dir)
	}
	if err := checkCalls(&cfg); err != nil {
		return nil, err
	}
	if len(cfg.Args) == 0 {
		cfg.Args = []string{"guest"}
	}
	if cfg.MaxCalls == 0 {
		cfg.MaxCalls = DefaultMaxCalls
	}
	if cfg.MaxSteps == 0 {
		cfg.MaxSteps = DefaultMaxSteps
	}
	return func(sim.NodeID) sim.Node {
		g := &Guest{cfg: cfg}
		for _, extension := range cfg.Extensions {
			g.ext = append(g.ext, extension())
		}
		return g
	}, nil
}

// checkCalls makes sure that no two host calls have the same name.
func checkCalls(cfg *Config) error {
	names := []string{callFail, callBuggify, callSignals}
	names = slices.AppendSeq(names, maps.Keys(cfg.Calls)) //dst:allow sorted below
	for _, extension := range cfg.Extensions {
		names = slices.AppendSeq(names, maps.Keys(extension().Calls())) //dst:allow sorted below
	}
	slices.Sort(names)
	for i := range names[1:] {
		if names[i] == names[i+1] {
			return fmt.Errorf("wasm: the host call %q is defined twice", names[i])
		}
	}
	return nil
}

// Guest is one run of a program, from the boot of its node to its end or to the
// next crash. It is a [sim.Node] and a [sim.Closer]: a run that has guests must end with
// [sim.Sim.Close], or their memory is never freed.
//
// The program runs in a coroutine. It has control only during a callback of the node,
// until it goes to sleep, so there is never more than one thing going on.
type Guest struct {
	cfg Config
	ctx sim.Context // of the callback in progress

	next    func() (parked, bool)
	stop    func()
	yield   func(parked) bool
	mod     api.Module
	steps   api.MutableGlobal // how many the program has left
	running bool              // the program has control
	closing bool              // the node is gone, or the run is over
	ended   bool              // the program has ended

	parked parked
	timer  sim.TimerID // zero if none is armed

	calls  uint64 // host calls so far
	burst  uint64 // host calls since the program last slept
	digest digest

	ext   []Extension
	files []*openFile // by descriptor, from fdFirstFile on; nil if closed

	signals bool // the program wants to be asked before it ends

	inbox  []byte
	answer []byte    // of the last host call
	lines  [2][]byte // unfinished lines of stdout and stderr
	stderr []byte    // the end of what was written there

	exited  bool // proc_exit was called or the program returned
	code    uint32
	failure *sim.Failure // why the host ended the program
	err     error        // how the program ended if it did not exit
}

var (
	_ sim.Node       = (*Guest)(nil)
	_ sim.Closer     = (*Guest)(nil)
	_ sim.Terminator = (*Guest)(nil)
)

// parked is what a sleeping program waits for.
type parked struct {
	until time.Duration // on the monotonic clock of the node; never if there is no limit
	inbox bool          // wakes up when something arrives
	disk  bool          // waits for a sync, and for nothing else
}

func (p parked) String() string {
	switch {
	case p.disk:
		return "waits for the disk"
	case p.until == never:
		return "waits for a message"
	case p.inbox:
		return "waits for a message or until " + p.until.String()
	default:
		return "sleeps until " + p.until.String()
	}
}

// Exited returns the exit code of the program if it has ended by itself.
func (g *Guest) Exited() (code int, ok bool) { return int(int32(g.code)), g.exited }

// Calls returns how many host calls the program has made.
func (g *Guest) Calls() uint64 { return g.calls }

// Start starts the program and lets it run until it first goes to sleep.
func (g *Guest) Start(ctx sim.Context) {
	g.next, g.stop = iter.Pull(g.run)
	g.resume(ctx)
}

// Receive hands a message to the extensions, and then to Config.Receive.
func (g *Guest) Receive(ctx sim.Context, from sim.NodeID, msg sim.Message) {
	for _, e := range g.ext {
		if e.Receive(ctx, g, from, msg) {
			return
		}
	}
	if g.cfg.Receive == nil {
		ctx.Failf("the program got a %T from %v, but its Config has no Receive", msg, from)
		return
	}
	g.cfg.Receive(ctx, g, from, msg)
}

// Timer wakes the program or tells the extension that has set the timer.
func (g *Guest) Timer(ctx sim.Context, id sim.TimerID, _ string) {
	if id == g.timer {
		g.timer = 0
		g.resume(ctx)
		return
	}
	for _, e := range g.ext {
		if e.Timer(ctx, g, id) {
			return
		}
	}
}

// Post puts a frame into the inbox of the program, where guest.Recv finds it, and wakes
// the program if it waits for that. ctx must be the context of a callback of the node. A
// program that has ended gets nothing.
func (g *Guest) Post(ctx sim.Context, frame []byte) { g.PostOn(ctx, Harness, frame) }

// PostOn puts frames for another part of the program into the inbox. It is for
// extensions. The program sees all of the frames when it wakes up.
func (g *Guest) PostOn(ctx sim.Context, ch Channel, frames ...[]byte) {
	if g.ended || g.closing || len(frames) == 0 {
		return
	}
	for _, frame := range frames {
		g.inbox = binary.LittleEndian.AppendUint32(g.inbox, uint32(len(frame)))
		g.inbox = append(append(g.inbox, byte(ch)), frame...)
	}
	if !g.parked.inbox {
		return // it has control, or sleeps; it will see the frame when it looks
	}
	if g.timer != 0 {
		ctx.CancelTimer(g.timer)
		g.timer = 0
	}
	g.resume(ctx)
}

// Terminate implements [sim.Terminator]. Like SIGTERM it ends a program that has not said that it
// wants to know (guest.Terminated), and otherwise only tells it.
func (g *Guest) Terminate(ctx sim.Context) bool {
	if g.ended {
		return true // the machine goes on without it, as it did before
	}
	if g.signals {
		g.PostOn(ctx, Signals, []byte{})
	}
	return g.signals
}

// Close ends the program without letting it do anything more.
func (g *Guest) Close() {
	g.closing = true
	if g.stop == nil || g.running {
		return // the next host call ends it
	}
	g.stop()
}

// resume gives control to the program until it sleeps or ends.
func (g *Guest) resume(ctx sim.Context) {
	g.ctx, g.burst, g.parked = ctx, 0, parked{}
	if g.steps != nil {
		g.steps.Set(g.cfg.MaxSteps)
	}
	g.running = true
	p, alive := g.next()
	g.running = false

	if alive {
		g.parked = p
		g.trace(p.String())
		if p.until != never {
			g.timer = ctx.SetTimer(p.until-ctx.Now(), wakeTag)
		}
	} else {
		g.ended = true
		g.finish() // without effect if the node has crashed
		for i := 0; i < len(g.ext) && g.exited && !g.closing; i++ {
			g.ext[i].Exited(ctx)
		}
	}
	g.ctx = nil
}

// trace records what the program did since it last slept. The digest covers all of its
// host calls and the number of steps, so that two runs that differ are told apart at once.
func (g *Guest) trace(what string) {
	if g.steps != nil {
		g.digest.uint64(g.steps.Get())
	}
	sim.DeviceOf(g.ctx).Trace(trace.KindGuest, "", g.calls, uint64(g.digest), what)
}

// run is the body of the coroutine.
func (g *Guest) run(yield func(parked) bool) {
	g.yield = yield
	ctx := context.WithValue(context.Background(), guestKey{}, g)
	ctx = experimental.WithMemoryAllocator(ctx, experimental.MemoryAllocatorFunc(allocate))
	// The empty name allows any number of instances.
	cfg := wazero.NewModuleConfig().WithName("").WithStartFunctions()
	mod, err := g.cfg.Module.runtime.InstantiateModule(ctx, g.cfg.Module.code, cfg)
	if err != nil {
		g.failure = &sim.Failure{Kind: sim.FailAborted, Msg: "cannot start the program: " + err.Error(), Err: err}
		return
	}
	g.mod = mod
	g.steps = mod.ExportedGlobal(stepsGlobal).(api.MutableGlobal) // see meter
	g.steps.Set(g.cfg.MaxSteps)
	_, g.err = mod.ExportedFunction(startFunction).Call(ctx)
	if g.err == nil {
		g.exited = true // _start returned, which no Go program does
	}
	if err := mod.Close(ctx); err != nil && g.err == nil {
		g.err = err
	}
}

// park suspends the program. It returns when there may be a reason to continue.
func (g *Guest) park(p parked) {
	if !g.yield(p) {
		g.unwind()
	}
}

// unwind leaves the program from within a host call. It does not return.
func (g *Guest) unwind() {
	const code = 1 // nobody looks at it
	_ = g.mod.CloseWithExitCode(context.Background(), code)
	panic(sys.NewExitError(code))
}

// abort ends the program with a failure of the run. It does not return.
func (g *Guest) abort(f sim.Failure) {
	g.failure = &f
	g.unwind()
}

// exit is the regular end of the program. It does not return.
func (g *Guest) exit(code uint32) {
	g.exited, g.code = true, code
	g.unwind()
}

// count charges a host call to the budget.
func (g *Guest) count(name string) {
	if g.closing {
		g.unwind() // the node crashed in the middle of a callback
	}
	g.calls++
	g.burst++
	if g.burst > g.cfg.MaxCalls {
		g.abort(sim.Failure{
			Kind: sim.FailLivelock,
			Msg:  fmt.Sprintf("the program made %d host calls without going to sleep; the next was %s", g.cfg.MaxCalls, name),
		})
	}
	g.digest.bytes([]byte(name))
}

// finish looks at how the program ended.
func (g *Guest) finish() {
	for i := range g.lines {
		if len(g.lines[i]) > 0 {
			g.log(i, g.lines[i])
			g.lines[i] = nil
		}
	}
	f := g.failure
	switch {
	case f != nil:
		g.trace("was stopped")
	case g.exited:
		g.trace(fmt.Sprintf("exited with code %d", int32(g.code)))
		f = g.judgeExit()
	case g.steps.Get() == 0:
		f = &sim.Failure{
			Kind: sim.FailLivelock, Err: g.err, Stack: g.err.Error(),
			Msg: fmt.Sprintf("the program computed %d steps without going to sleep; it may be in an endless loop", g.cfg.MaxSteps),
		}
	default: // a trap, or a panic in a function of the harness
		first, _, _ := strings.Cut(g.err.Error(), "\n")
		f = &sim.Failure{Kind: sim.FailPanic, Err: g.err, Msg: first, Stack: g.err.Error()}
	}
	if f != nil {
		if f.Stack == "" {
			f.Stack = string(g.stderr)
		}
		sim.DeviceOf(g.ctx).Fail(*f)
	}
}

// judgeExit returns the failure that an exit code means, or nil. The Go runtime ends
// with code 2 after a panic and after errors of its own, and says why on stderr.
func (g *Guest) judgeExit() *sim.Failure {
	if g.code == 0 {
		return nil
	}
	f := &sim.Failure{Kind: sim.FailExit, Msg: fmt.Sprintf("the program exited with code %d", int32(g.code))}
	if g.code != 2 {
		return f
	}
	for _, line := range bytes.Split(g.stderr, []byte("\n")) { // the last one counts
		msg, fatal := bytes.CutPrefix(line, []byte("fatal error: "))
		switch {
		case fatal && bytes.HasSuffix(msg, []byte("deadlock!")):
			f.Kind, f.Msg = sim.FailDeadlock, string(msg)
		case fatal, bytes.HasPrefix(line, []byte("panic: ")):
			f.Kind, f.Msg = sim.FailPanic, string(line)
		}
	}
	return f
}

// write takes output of the program and logs it line by line.
func (g *Guest) write(fd int, p []byte) {
	if fd == fdStderr {
		g.stderr = append(g.stderr, p...)
		if len(g.stderr) > 2*maxStderr {
			g.stderr = append([]byte{}, g.stderr[len(g.stderr)-maxStderr:]...)
		}
	}
	i := fd - fdStdout
	g.lines[i] = append(g.lines[i], p...)
	buf := g.lines[i]
	for {
		end := bytes.IndexByte(buf, '\n')
		skip := 1
		if end < 0 || end > maxLine {
			if len(buf) <= maxLine {
				break
			}
			end, skip = maxLine, 0
		}
		g.log(i, buf[:end])
		buf = buf[end+skip:]
	}
	g.lines[i] = buf
}

func (g *Guest) log(stream int, line []byte) {
	if stream == fdStderr-fdStdout {
		g.ctx.Logf("stderr: %s", line)
		return
	}
	g.ctx.Logf("%s", line)
}

// digest is a running hash of what goes between the program and the host.
type digest uint64

func (d *digest) uint64(v uint64) {
	const prime = 0x9e3779b97f4a7c15
	*d = digest(bits.RotateLeft64((uint64(*d)^v)*prime, 29))
}

func (d *digest) bytes(b []byte) {
	d.uint64(uint64(len(b)))
	d.uint64(canon.Hash64(b))
}
