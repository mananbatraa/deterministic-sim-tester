package wasm

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
)

// A program that computes forever never gives control back, and a limit on real time would make the verdict
// depend on the machine. So programs are changed before they are compiled: every loop counts down, and
// the program traps when the count is at zero. Go code cannot go on for long without a loop, as every function
// that calls another one has one, too. The count is a new global, which the engine sets again
// whenever the program gets control. In front of the body of each loop goes
//
//	global.get steps; i64.eqz; if; unreachable; end
//	global.get steps; i64.const 1; i64.sub; global.set steps
//
// That costs much less than the way in which wazero can interrupt a program.

// stepsGlobal is the name under which the count is exported.
const stepsGlobal = "dst.steps"

// Sections of a module, and other codes of the binary format.
const (
	sectionImport = 2
	sectionGlobal = 6
	sectionExport = 7
	sectionCode   = 10

	importFunction = 0
	importTable    = 1
	importMemory   = 2
	importGlobal   = 3
	exportGlobal   = 3

	typeI64 = 0x7e

	opLoop  = 0x03
	opEnd   = 0x0b
	opFirst = 0x45 // from here to opLast, instructions have no operands
	opLast  = 0xc4
	opMore  = 0xfc // the number of the instruction follows
)

var errCut = errors.New("the module ends too early")

// reader takes a module apart. After an error it only returns zeros.
type reader struct {
	b   []byte
	at  int
	err error
}

func (r *reader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
	r.at = len(r.b)
}

func (r *reader) done() bool { return r.at >= len(r.b) }

func (r *reader) byte() byte {
	if r.done() {
		r.fail(errCut)
		return 0
	}
	r.at++
	return r.b[r.at-1]
}

func (r *reader) take(n uint64) []byte {
	if n > uint64(len(r.b)-r.at) {
		r.fail(errCut)
		return nil
	}
	r.at += int(n)
	return r.b[r.at-int(n) : r.at]
}

// uint reads an unsigned number of up to 32 bits.
func (r *reader) uint() uint64 {
	v, n := binary.Uvarint(r.b[r.at:])
	if n <= 0 || n > 5 || v >= 1<<32 {
		r.fail(errors.New("a number is malformed"))
		return 0
	}
	r.at += n
	return v
}

// skipInt passes over a signed number.
func (r *reader) skipInt() {
	for range 10 {
		if r.byte() < 0x80 {
			return
		}
	}
	r.fail(errors.New("a number is malformed"))
}

func (r *reader) skipUints(n uint64) {
	for ; n > 0 && r.err == nil; n-- {
		r.uint()
	}
}

func (r *reader) skipLimits() {
	if r.byte()&1 != 0 {
		r.uint()
	}
	r.uint()
}

type section struct {
	id      byte
	content []byte
}

// meter adds the count to a module.
func meter(module []byte) ([]byte, error) {
	const magic = "\x00asm\x01\x00\x00\x00"
	if len(module) < len(magic) || string(module[:len(magic)]) != magic {
		return nil, errors.New("not a WebAssembly module")
	}
	r := &reader{b: module, at: len(magic)}
	var sections []section
	for !r.done() {
		id := r.byte()
		sections = append(sections, section{id, r.take(r.uint())})
	}
	if r.err != nil {
		return nil, r.err
	}
	find := func(id byte) int { return slices.IndexFunc(sections, func(s section) bool { return s.id == id }) }

	var steps uint64 // the number of the new global: imported ones come first
	if i := find(sectionImport); i >= 0 {
		n, err := importedGlobals(sections[i].content)
		if err != nil {
			return nil, err
		}
		steps = n
	}
	// add puts one more item at the end of a list, which begins with its length.
	add := func(id byte, item func(n uint64) []byte) error {
		i := find(id)
		if i < 0 {
			// The numbers of sections before the code are in order, except for custom ones (0).
			if i = slices.IndexFunc(sections, func(s section) bool { return s.id > id }); i < 0 {
				i = len(sections)
			}
			sections = slices.Insert(sections, i, section{id, []byte{0}})
		}
		r := &reader{b: sections[i].content}
		n := r.uint()
		if r.err != nil {
			return r.err
		}
		sections[i].content = slices.Concat(binary.AppendUvarint(nil, n+1), r.b[r.at:], item(n))
		return nil
	}
	if err := add(sectionGlobal, func(n uint64) []byte {
		steps += n
		return []byte{typeI64, 1, 0x42, 0, opEnd} // variable, at first zero
	}); err != nil {
		return nil, err
	}
	if err := add(sectionExport, func(uint64) []byte {
		name := append([]byte{byte(len(stepsGlobal))}, stepsGlobal...)
		return binary.AppendUvarint(append(name, exportGlobal), steps)
	}); err != nil {
		return nil, err
	}
	if i := find(sectionCode); i >= 0 {
		code, err := meterCode(sections[i].content, steps)
		if err != nil {
			return nil, err
		}
		sections[i].content = code
	}

	out := make([]byte, 0, len(module)+len(module)/8)
	out = append(out, magic...)
	for _, s := range sections {
		out = binary.AppendUvarint(append(out, s.id), uint64(len(s.content)))
		out = append(out, s.content...)
	}
	return out, nil
}

func importedGlobals(content []byte) (uint64, error) {
	r := &reader{b: content}
	var globals uint64
	for n := r.uint(); n > 0 && r.err == nil; n-- {
		r.take(r.uint()) // module
		r.take(r.uint()) // name
		switch kind := r.byte(); kind {
		case importFunction:
			r.uint()
		case importTable:
			r.byte()
			r.skipLimits()
		case importMemory:
			r.skipLimits()
		case importGlobal:
			r.take(2)
			globals++
		default:
			r.fail(fmt.Errorf("an import has the unknown kind %d", kind))
		}
	}
	return globals, r.err
}

// meterCode rewrites the bodies of all functions.
func meterCode(content []byte, steps uint64) ([]byte, error) {
	get := binary.AppendUvarint([]byte{0x23}, steps)
	set := binary.AppendUvarint([]byte{0x24}, steps)
	count := slices.Concat(get, []byte{0x50, 0x04, 0x40, 0x00, opEnd}, get, []byte{0x42, 1, 0x7d}, set)

	r := &reader{b: content}
	n := r.uint()
	out := binary.AppendUvarint(make([]byte, 0, len(content)+len(content)/8), n)
	var body []byte
	for i := uint64(0); i < n && r.err == nil; i++ {
		f := &reader{b: r.take(r.uint())}
		for groups := f.uint(); groups > 0 && f.err == nil; groups-- { // of local variables
			f.uint()
			f.byte()
		}
		body = body[:0]
		copied := 0
		for !f.done() {
			if f.instruction() == opLoop {
				body = append(append(body, f.b[copied:f.at]...), count...)
				copied = f.at
			}
		}
		if f.err != nil {
			return nil, fmt.Errorf("function %d: %w", i, f.err)
		}
		body = append(body, f.b[copied:]...)
		out = append(binary.AppendUvarint(out, uint64(len(body))), body...)
	}
	return out, r.err
}

// instruction passes over one instruction and returns its code.
func (r *reader) instruction() byte {
	op := r.byte()
	switch {
	case op >= opFirst && op <= opLast:
	case op == 0x02, op == opLoop, op == 0x04: // block, loop, if
		r.skipInt() // the type
	case op == 0x0c, op == 0x0d, op == 0x10, // br, br_if, call
		op >= 0x20 && op <= 0x26,           // variables and tables
		op == 0x3f, op == 0x40, op == 0xd2, // memory.size, memory.grow, ref.func
		op == 0xd0: // ref.null
		r.uint()
	case op == 0x0e: // br_table
		r.skipUints(r.uint() + 1)
	case op == 0x11: // call_indirect
		r.skipUints(2)
	case op == 0x1c: // select with types
		r.take(r.uint())
	case op >= 0x28 && op <= 0x3e: // load, store
		r.skipUints(2)
	case op == 0x41, op == 0x42: // constants
		r.skipInt()
	case op == 0x43:
		r.take(4)
	case op == 0x44:
		r.take(8)
	case op == opMore:
		switch sub := r.uint(); sub {
		case 0, 1, 2, 3, 4, 5, 6, 7: // conversions
		case 9, 11, 13, 15, 16, 17:
			r.uint()
		case 8, 10, 12, 14:
			r.skipUints(2)
		default:
			r.fail(fmt.Errorf("the instruction 0xfc %d is not supported", sub))
		}
	case op == 0x00, op == 0x01, op == 0x05, op == opEnd, op == 0x0f, op == 0x1a, op == 0x1b, op == 0xd1:
	default:
		r.fail(fmt.Errorf("the instruction %#x is not supported", op))
	}
	return op
}
