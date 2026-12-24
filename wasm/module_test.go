package wasm

import (
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// tiny is a small module, written by hand: it imports functions, exports a memory of one
// page and has a function _start with the given instructions.
type tiny struct {
	imports  []tinyImport
	body     []byte
	noMemory bool
	noStart  bool
	params   int  // of _start
	wide     bool // the results of the imports are i64
}

type tinyImport struct {
	module, name    string
	params, results int // all of them i32
}

func (m tiny) encode() []byte {
	vec := func(items ...[]byte) []byte { return append([]byte{byte(len(items))}, slices.Concat(items...)...) }
	str := func(s string) []byte { return append([]byte{byte(len(s))}, s...) }
	i32s := func(n int) []byte { return append([]byte{byte(n)}, slices.Repeat([]byte{0x7f}, n)...) }
	section := func(id byte, content []byte) []byte {
		return append([]byte{id, byte(len(content))}, content...)
	}
	types := [][]byte{slices.Concat([]byte{0x60}, i32s(m.params), i32s(0))}
	var imports, exports [][]byte
	for i, f := range m.imports {
		results := i32s(f.results)
		if m.wide {
			results = append([]byte{byte(f.results)}, slices.Repeat([]byte{0x7e}, f.results)...)
		}
		types = append(types, slices.Concat([]byte{0x60}, i32s(f.params), results))
		imports = append(imports, slices.Concat(str(f.module), str(f.name), []byte{0, byte(i + 1)}))
	}
	if !m.noStart {
		exports = append(exports, append(str("_start"), 0, byte(len(m.imports))))
	}
	if !m.noMemory {
		exports = append(exports, append(str("memory"), 2, 0))
	}
	code := slices.Concat([]byte{0}, m.body, []byte{0x0b})
	return slices.Concat([]byte("\x00asm\x01\x00\x00\x00"),
		section(1, vec(types...)),
		section(2, vec(imports...)),
		section(3, []byte{1, 0}),
		section(5, []byte{1, 0, 1}),
		section(7, vec(exports...)),
		section(10, vec(append([]byte{byte(len(code))}, code...))),
	)
}

// push returns the instructions that put small numbers on the stack.
func push(values ...byte) []byte {
	var b []byte
	for _, v := range values {
		b = append(b, 0x41, v) // i32.const, for v < 64
	}
	return b
}

const (
	opUnreachable = 0x00
	opCall        = 0x10
	opDrop        = 0x1a
	minusOne      = 0x7f
)

func TestCompileRefuses(t *testing.T) {
	big := tiny{}.encode()
	for _, tt := range []struct {
		name   string
		binary []byte
		o      Options
		want   string
	}{
		{"nothing", nil, Options{}, "compile"},
		{"no module", []byte("#!/bin/sh"), Options{}, "compile"},
		{"cut off", big[:len(big)-3], Options{}, "compile"},
		{"library", tiny{noStart: true}.encode(), Options{}, "not a program"},
		{"start with parameters", tiny{params: 1}.encode(), Options{}, "not a program"},
		{"no memory", tiny{noMemory: true}.encode(), Options{}, "does not export its memory"},
		{"unknown module", tiny{imports: []tinyImport{{"env", "f", 0, 0}}}.encode(), Options{}, `f from the unknown module "env"`},
		{"unknown host call", tiny{imports: []tinyImport{{"dst", "f", 0, 0}}}.encode(), Options{}, `"f" from "dst"`},
		{"wrong type", tiny{imports: []tinyImport{{"dst", "take", 2, 1}}}.encode(), Options{}, "dst.take with the wrong type (i32, i32) -> (i32)"},
		{"wrong type in WASI", tiny{imports: []tinyImport{{wasiModule, "sched_yield", 0, 0}}}.encode(), Options{}, "sched_yield with the wrong type"},
		{"negative limit", big, Options{MemoryLimit: -1}, "memory limit"},
		{"small limit", big, Options{MemoryLimit: pageSize - 1}, "memory limit"},
		{"large limit", big, Options{MemoryLimit: maxMemory + 1}, "memory limit"},
		{"cache is a file", big, Options{CacheDir: os.Args[0]}, "cache"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			m, err := Compile(tt.binary, tt.o)
			if err == nil || m != nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one with %q", err, tt.want)
			}
		})
	}
}

// runTiny runs a module on a node and returns how it ended.
func runTiny(t *testing.T, m tiny, cfg Config) (*Guest, *sim.Failure) {
	t.Helper()
	module, err := Compile(m.encode(), Options{CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := module.Close(); err != nil {
			t.Error(err)
		}
	})
	cfg.Module = module
	f, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	s, err := sim.New(sim.Config{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	id := s.AddNode("tiny", f)
	res := s.Run()
	return s.Node(id).(*Guest), res.Failure
}

func TestAProgramThatJustReturnsHasExited(t *testing.T) {
	g, f := runTiny(t, tiny{}, Config{})
	if code, ok := g.Exited(); f != nil || !ok || code != 0 || g.Calls() != 0 {
		t.Errorf("exit code %d, %v, failure %v, %d calls", code, ok, f, g.Calls())
	}
}

func TestATrapFailsTheRun(t *testing.T) {
	g, f := runTiny(t, tiny{body: []byte{opUnreachable}}, Config{})
	if f == nil || f.Kind != sim.FailPanic || f.Msg != "wasm error: unreachable" || !strings.Contains(f.Stack, "stack trace") {
		t.Errorf("failure = %v", f)
	}
	if _, ok := g.Exited(); ok {
		t.Error("it has exited")
	}
}

// Calls that a Go program never makes in this way.
func TestHostFunctionsCheckTheirArguments(t *testing.T) {
	wasiCall := func(name string, args ...byte) tiny {
		body := append(push(args...), opCall, 0)
		// The result decides about the exit code.
		return tiny{
			imports: []tinyImport{{wasiModule, name, len(args), 1}, {wasiModule, "proc_exit", 1, 0}},
			body:    append(body, opCall, 1),
		}
	}
	for _, tt := range []struct {
		name string
		args []byte
		want errno
	}{
		{"args_sizes_get", []byte{0, 4}, errnoSuccess},
		{"args_sizes_get", []byte{minusOne, 4}, errnoFault},
		{"args_sizes_get", []byte{0, minusOne}, errnoFault},
		{"args_get", []byte{minusOne, 0}, errnoFault},
		{"args_get", []byte{0, minusOne}, errnoFault},
		{"environ_sizes_get", []byte{0, minusOne}, errnoFault},
		{"clock_res_get", []byte{1, 0}, errnoSuccess},
		{"clock_res_get", []byte{2, 0}, errnoInval},
		{"clock_res_get", []byte{0, minusOne}, errnoFault},
		{"random_get", []byte{0, 0}, errnoSuccess},
		{"random_get", []byte{1, minusOne}, errnoFault},
		{"poll_oneoff", []byte{minusOne, 0, 1, 0}, errnoFault},
		{"poll_oneoff", []byte{0, 0, minusOne, 0}, errnoInval},
		{"poll_oneoff", []byte{0, minusOne, 1, 0}, errnoFault}, // zeros are a clock that is due at once
		{"poll_oneoff", []byte{0, 0, 1, minusOne}, errnoFault},
		{"fd_write", []byte{1, minusOne, 1, 0}, errnoFault},
		{"fd_write", []byte{1, 0, 0, minusOne}, errnoFault},
		{"fd_write", []byte{0, 0, 0, 0}, errnoBadf},
		{"fd_write", []byte{fdInbox, 0, 0, 0}, errnoBadf},
		{"fd_read", []byte{fdInbox, 0, 0, 0}, errnoAgain},
		{"fd_read", []byte{fdStdout, 0, 0, 0}, errnoBadf},
		{"fd_read", []byte{fdStdin, minusOne, 1, 0}, errnoFault},
		{"fd_fdstat_get", []byte{4, 0}, errnoBadf},
		{"fd_fdstat_get", []byte{3, minusOne}, errnoFault},
		{"fd_filestat_get", []byte{0, minusOne}, errnoFault},
		{"fd_close", []byte{3}, errnoSuccess},
		{"fd_close", []byte{minusOne}, errnoBadf},
		{"fd_prestat_get", []byte{3, 0}, errnoBadf},
		{"sched_yield", nil, errnoSuccess},
	} {
		g, f := runTiny(t, wasiCall(tt.name, tt.args...), Config{})
		code, ok := g.Exited()
		if !ok || errno(code) != tt.want || (f == nil) != (tt.want == errnoSuccess) || g.Calls() != 2 {
			t.Errorf("%s%v = %d (%v), want %d; failure %v", tt.name, tt.args, code, ok, tt.want, f)
		}
	}
}

func TestTheBridgeChecksItsArguments(t *testing.T) {
	take := tiny{imports: []tinyImport{{bridgeModule, "take", 1, 0}}, body: append(push(minusOne), opCall, 0)}
	if _, f := runTiny(t, take, Config{}); f == nil || f.Kind != sim.FailMisuse || !strings.Contains(f.Msg, "outside of the memory") {
		t.Errorf("take: failure = %v", f)
	}
	for _, args := range [][]byte{{minusOne, 1, 0, 0}, {0, minusOne, 0, 0}, {0, 0, minusOne, 1}, {0, 0, 0, minusOne}} {
		call := tiny{imports: []tinyImport{{bridgeModule, "call", 4, 1}}, body: append(push(args...), opCall, 0, opDrop)}
		if _, err := Compile(call.encode(), Options{}); err == nil || !strings.Contains(err.Error(), "wrong type") {
			t.Errorf("the result has 64 bits, but the error is %v", err)
		}
		call.wide = true
		if _, f := runTiny(t, call, Config{}); f == nil || f.Kind != sim.FailMisuse || !strings.Contains(f.Msg, "outside of the memory") {
			t.Errorf("call%v: failure = %v", args, f)
		}
	}
}

func TestUnusedFunctionsAreNoProblem(t *testing.T) {
	m := tiny{imports: []tinyImport{{wasiModule, "sock_open", 3, 1}}}
	if _, f := runTiny(t, m, Config{}); f != nil {
		t.Errorf("imported, but not called: %v", f)
	}
	m.body = append(push(0, 0, 0), opCall, 0, opDrop)
	if _, f := runTiny(t, m, Config{}); f == nil || f.Kind != sim.FailMisuse || !strings.Contains(f.Msg, "sock_open") {
		t.Errorf("failure = %v", f)
	}
}

func TestHashNamesTheProgram(t *testing.T) {
	hash := func(m tiny) string {
		c, err := Compile(m.encode(), Options{})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = c.Close() }()
		return c.Hash()
	}
	a, b := hash(tiny{}), hash(tiny{body: push()})
	if c := hash(tiny{body: []byte{0x01}}); a != b || a == c || len(a) != 64 {
		t.Errorf("hashes %s %s %s", a, b, c)
	}
}
