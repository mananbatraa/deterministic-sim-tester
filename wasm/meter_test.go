package wasm

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tetratelabs/wazero"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// loops returns a program that counts a local variable down from n in a loop.
func loops(n byte) []byte {
	return []byte{
		0x41, n, 0x21, 0, // i32.const n; local.set 0
		0x03, 0x40, // loop
		0x20, 0, 0x41, 1, 0x6b, 0x22, 0, // local.get 0; i32.const 1; i32.sub; local.tee 0
		0x0d, 0, 0x0b, // br_if 0; end
	}
}

// withLocals encodes a program that has a number of local variables of type i32.
func withLocals(m tiny, locals byte) []byte {
	b := m.encode()
	code := slices.Concat([]byte{1, locals, 0x7f}, m.body, []byte{opEnd})
	// The code is the last section: number, length, one function, length of its body.
	head := b[:len(b)-len(m.body)-6]
	return slices.Concat(head, []byte{sectionCode, byte(len(code) + 2), 1, byte(len(code))}, code)
}

func TestEveryRoundOfALoopIsAStep(t *testing.T) {
	const rounds = 10
	binary := withLocals(tiny{body: loops(rounds)}, 1)
	for _, interpret := range []bool{false, true} {
		for steps, want := range map[uint64]bool{rounds - 1: false, rounds: true, rounds + 1: true} {
			m, err := Compile(binary, Options{Interpret: interpret})
			if err != nil {
				t.Fatal(err)
			}
			f, err := New(Config{Module: m, MaxSteps: steps})
			if err != nil {
				t.Fatal(err)
			}
			s, err := sim.New(sim.Config{})
			if err != nil {
				t.Fatal(err)
			}
			id := s.AddNode("loop", f)
			res := s.Run()
			left := s.Node(id).(*Guest).steps.Get()
			if want && (res.Failure != nil || left != steps-rounds) || !want && (res.Failure == nil || res.Failure.Kind != sim.FailLivelock) {
				t.Errorf("%d steps for %d rounds: %v, %d left", steps, rounds, res.Failure, left)
			}
			s.Close()
			if err := m.Close(); err != nil {
				t.Error(err)
			}
		}
	}
}

// The new global comes after those that are imported and those that are there.
func TestMeterFindsItsPlaceInTheModule(t *testing.T) {
	const i32, i64, function = 0x7f, 0x7e, 0x60
	section := func(id byte, content ...byte) []byte { return append([]byte{id, byte(len(content))}, content...) }
	str := func(s string) []byte { return append([]byte{byte(len(s))}, s...) }
	module := slices.Concat([]byte("\x00asm\x01\x00\x00\x00"),
		section(1, 1, function, 0, 0),
		section(sectionImport, slices.Concat([]byte{5},
			str("env"), str("f"), []byte{importFunction, 0},
			str("env"), str("t"), []byte{importTable, 0x70, 0, 1},
			str("env"), str("m"), []byte{importMemory, 1, 1, 2},
			str("env"), str("g"), []byte{importGlobal, i32, 0},
			str("env"), str("h"), []byte{importGlobal, i64, 0})...),
		section(0, append(str("note"), 1, 2, 3)...), // a custom section can be anywhere
		section(sectionGlobal, 1, i32, 1, 0x41, 7, opEnd),
	)
	out, err := meter(module)
	if err != nil {
		t.Fatal(err)
	}
	global := []byte{2, i32, 1, 0x41, 7, opEnd, i64, 1, 0x42, 0, opEnd}
	export := slices.Concat([]byte{1}, str(stepsGlobal), []byte{exportGlobal, 3})
	want := slices.Concat(module[:len(module)-8], section(sectionGlobal, global...), section(sectionExport, export...))
	if !bytes.Equal(out, want) {
		t.Errorf("got  %x\nwant %x", out, want)
	}
	// wazero accepts it.
	ctx := context.Background()
	r := wazero.NewRuntime(ctx)
	defer func() { _ = r.Close(ctx) }()
	if _, err := r.CompileModule(ctx, out); err != nil {
		t.Error(err)
	}
}

// One of each kind of instruction. The code need not make sense, only its length does.
func TestInstructionLengths(t *testing.T) {
	for _, code := range [][]byte{
		{0x00}, {0x01}, {0x05}, {0x0b}, {0x0f}, {0x1a}, {0x1b}, {0x45}, {0xa7}, {0xc4}, {0xd1},
		{0x02, 0x40}, {0x03, 0x7f}, {0x04, 0x80, 0x01}, {0x0c, 0x81, 0x02}, {0x0d, 0}, {0x10, 0xff, 0xff, 0x03},
		{0x0e, 0, 9}, {0x0e, 3, 1, 2, 0x80, 0x01, 4}, {0x11, 5, 0}, {0x1c, 1, 0x7f},
		{0x20, 1}, {0x21, 1}, {0x22, 1}, {0x23, 1}, {0x24, 1}, {0x25, 1}, {0x26, 1},
		{0x28, 2, 0x80, 0x80, 0x01}, {0x3e, 0, 4}, {0x3f, 0}, {0x40, 0},
		{0x41, 0x7f}, {0x41, 0xff, 0xff, 0xff, 0xff, 0x07}, {0x42, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x80, 0x7f},
		{0x43, 3, 3, 3, 3}, {0x44, 3, 3, 3, 3, 3, 3, 3, 3}, {0xd0, 0x70}, {0xd2, 0},
		{0xfc, 7}, {0xfc, 8, 0, 0}, {0xfc, 9, 0}, {0xfc, 10, 0, 0}, {0xfc, 11, 0}, {0xfc, 17, 3},
	} {
		r := &reader{b: append(slices.Clone(code), 0x03, 0x03, 0x03)}
		if op := r.instruction(); r.err != nil || op != code[0] || r.at != len(code) {
			t.Errorf("% x: %d bytes, code %#x, %v", code, r.at, op, r.err)
		}
		if len(code) > 1 {
			r = &reader{b: code[:len(code)-1]}
			if r.instruction(); r.err == nil {
				t.Errorf("% x is cut off, and nobody notices", code)
			}
		}
	}
	for _, code := range [][]byte{{0xfd, 0}, {0xfc, 18}, {0x12, 0}, {0x06, 0x40}, {0xff}} {
		r := &reader{b: append(code, 0, 0, 0)}
		if r.instruction(); r.err == nil || !strings.Contains(r.err.Error(), "not supported") {
			t.Errorf("% x: %v", code, r.err)
		}
	}
}

func TestMeterRefusesDamage(t *testing.T) {
	good := withLocals(tiny{imports: []tinyImport{{wasiModule, "sched_yield", 0, 1}}, body: loops(3)}, 1)
	if _, err := meter(good); err != nil {
		t.Fatal(err)
	}
	for n := range good {
		if out, err := meter(good[:n]); err == nil && n != 8 { // the magic alone is an empty module
			// It ends between two sections, so what comes out is a module, too.
			if _, err := meter(out); err != nil {
				t.Errorf("the first %d bytes: %v", n, err)
			}
		}
	}
}

// Damaged modules give errors and never a panic.
func FuzzMeterDamaged(f *testing.F) {
	f.Add(tiny{}.encode())
	f.Add(withLocals(tiny{imports: []tinyImport{{wasiModule, "proc_exit", 1, 0}}, body: loops(3)}, 1))
	f.Fuzz(func(t *testing.T, module []byte) {
		// wazero is not asked: a few bytes can make it take all memory.
		out, err := meter(module)
		if err != nil {
			return
		}
		if _, err := meter(out); err != nil {
			t.Errorf("the result is no module: %v", err)
		}
	})
}

// Whatever wazero accepts as the code of a function, it still accepts with the count.
func FuzzMeterCode(f *testing.F) {
	f.Add([]byte{})
	f.Add(loops(3))
	f.Add(append(push(1), 0x0e, 0, 0))
	f.Add([]byte{0x41, 0, 0x03, 0x7f, 0x03, 0x40, opEnd, 0x41, 1, opEnd, opDrop, opDrop})
	ctx := context.Background()
	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	f.Cleanup(func() { _ = r.Close(ctx) })
	f.Fuzz(func(t *testing.T, body []byte) {
		if len(body) > 100 {
			return // tiny has no longer ones
		}
		module := withLocals(tiny{body: body}, 1)
		m, err := r.CompileModule(ctx, module)
		if err != nil {
			return
		}
		defer func() { _ = m.Close(ctx) }()
		out, err := meter(module)
		if err != nil {
			if strings.Contains(err.Error(), "not supported") {
				return
			}
			t.Fatalf("good code is refused: %v", err)
		}
		n, err := r.CompileModule(ctx, out)
		if err != nil {
			t.Fatalf("broken by the count: %v", err)
		}
		_ = n.Close(ctx)
	})
}

// A real program has instructions of nearly every kind.
func TestMeterARealProgram(t *testing.T) {
	out := filepath.Join(t.TempDir(), "guest.wasm")
	cmd := exec.Command("go", "build", "-ldflags=-s -w", "-o", out, "./testdata/guest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=")
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, msg)
	}
	module, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	metered, err := meter(module)
	if err != nil {
		t.Fatal(err)
	}
	if grown := float64(len(metered)) / float64(len(module)); grown < 1.001 || grown > 1.3 {
		t.Errorf("the program is %.2f times as large", grown)
	}
	ctx := context.Background()
	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter()) // checks the types of all instructions
	defer func() { _ = r.Close(ctx) }()
	if _, err := r.CompileModule(ctx, metered); err != nil {
		t.Error(err)
	}
}
