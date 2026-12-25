package wasm

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"github.com/tetratelabs/wazero/api"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

const (
	startFunction = "_start"
	wasiModule    = "wasi_snapshot_preview1"
	bridgeModule  = "dst"
)

// errno is an error number of WASI.
type errno uint32

const (
	errnoSuccess errno = 0
	errnoAgain   errno = 6
	errnoBadf    errno = 8
	errnoBusy    errno = 10
	errnoExist   errno = 20
	errnoFault   errno = 21
	errnoInval   errno = 28
	errnoIO      errno = 29
	errnoIsdir   errno = 31
	errnoMfile   errno = 33
	errnoNoent   errno = 44
	errnoNospc   errno = 51
	errnoNotdir  errno = 54
	errnoSpipe   errno = 70
)

// File descriptors that are always open. Those of files follow.
const (
	fdStdin  = 0
	fdStdout = 1
	fdStderr = 2
	fdInbox  = 3
	fdRoot   = 4 // the directory "/", if there are files

	fdFirstFile = 5
)

const (
	clockRealtime  = 0
	clockMonotonic = 1

	eventClock = 0
	eventRead  = 1
	eventWrite = 2

	flagAbstime  = 1 // of a clock subscription
	flagHangup   = 1 // of a read event
	flagNonblock = 4 // of a file descriptor

	fileCharacterDevice = 2
	allRights           = 1<<29 - 1

	subscriptionSize = 48
	eventSize        = 32
	iovecSize        = 8
	maxSubscriptions = 1 << 16
)

// monotonicStart is what the monotonic clock of a guest shows at time zero. The
// Go runtime takes a zero for a broken clock.
const monotonicStart = time.Second

// hostFunc is a function that the program can import.
type hostFunc struct {
	params, results []api.ValueType
	call            func(g *Guest, m mem, stack []uint64)
}

// guestKey is the key of the *Guest in the context of a call.
type guestKey struct{}

// export wraps the function with what is common to all: the budget, and the
// digest of everything that the program does and is told.
func (f hostFunc) export(name string) api.GoModuleFunc {
	return func(ctx context.Context, mod api.Module, stack []uint64) {
		g := ctx.Value(guestKey{}).(*Guest)
		g.count(name)
		for i, t := range f.params {
			if t == i32 {
				stack[i] = uint64(uint32(stack[i])) // the upper half is undefined
			}
			g.digest.uint64(stack[i])
		}
		f.call(g, mem{mod.Memory()}, stack)
		if len(f.results) > 0 {
			g.digest.uint64(stack[0])
		}
	}
}

const (
	i32 = api.ValueTypeI32
	i64 = api.ValueTypeI64
)

// wasi declares a function of WASI that returns an error number.
func wasi(call func(g *Guest, m mem, args []uint64) errno, params ...api.ValueType) hostFunc {
	return hostFunc{params: params, results: []api.ValueType{i32}, call: func(g *Guest, m mem, stack []uint64) {
		stack[0] = uint64(call(g, m, stack))
	}}
}

// hostModules has everything that is simulated. The functions of WASI that a Go
// program may import but that are missing here lead to unsupported.
var hostModules = map[string]map[string]hostFunc{
	wasiModule: {
		"args_get":              wasi(func(g *Guest, m mem, a []uint64) errno { return stringsGet(g, m, g.cfg.Args, a) }, i32, i32),
		"args_sizes_get":        wasi(func(g *Guest, m mem, a []uint64) errno { return stringSizes(m, g.cfg.Args, a) }, i32, i32),
		"environ_get":           wasi(func(g *Guest, m mem, a []uint64) errno { return stringsGet(g, m, g.cfg.Env, a) }, i32, i32),
		"environ_sizes_get":     wasi(func(g *Guest, m mem, a []uint64) errno { return stringSizes(m, g.cfg.Env, a) }, i32, i32),
		"clock_res_get":         wasi(clockResGet, i32, i32),
		"clock_time_get":        wasi(clockTimeGet, i32, i64, i32),
		"random_get":            wasi(randomGet, i32, i32),
		"poll_oneoff":           wasi(pollOneoff, i32, i32, i32, i32),
		"sched_yield":           wasi(func(*Guest, mem, []uint64) errno { return errnoSuccess }),
		"proc_exit":             {params: []api.ValueType{i32}, call: procExit},
		"fd_read":               wasi(fdRead, i32, i32, i32, i32),
		"fd_write":              wasi(fdWrite, i32, i32, i32, i32),
		"fd_close":              wasi(fdClose, i32),
		"fd_sync":               wasi(fdSync, i32),
		"fd_datasync":           wasi(fdSync, i32),
		"fd_seek":               wasi(fdSeek, i32, i64, i32, i32),
		"fd_pread":              wasi(fdPread, i32, i32, i32, i64, i32),
		"fd_pwrite":             wasi(fdPwrite, i32, i32, i32, i64, i32),
		"fd_fdstat_set_flags":   wasi(fdSetFlags, i32, i32),
		"fd_fdstat_get":         wasi(fdStat, i32, i32),
		"fd_filestat_get":       wasi(fdFilestat, i32, i32),
		"fd_filestat_set_size":  wasi(fdSetSize, i32, i64),
		"fd_readdir":            wasi(fdReaddir, i32, i32, i32, i64, i32),
		"fd_prestat_get":        wasi(fdPrestat, i32, i32),
		"fd_prestat_dir_name":   wasi(fdPrestatName, i32, i32, i32),
		"path_open":             wasi(pathOpen, i32, i32, i32, i32, i32, i64, i64, i32, i32),
		"path_filestat_get":     wasi(pathFilestat, i32, i32, i32, i32, i32),
		"path_create_directory": wasi(pathMkdir, i32, i32, i32),
		"path_remove_directory": wasi(pathRmdir, i32, i32, i32),
		"path_unlink_file":      wasi(pathUnlink, i32, i32, i32),
		"path_rename":           wasi(pathRename, i32, i32, i32, i32, i32, i32),
		// There are no links.
		"path_readlink": wasi(func(*Guest, mem, []uint64) errno { return errnoInval }, i32, i32, i32, i32, i32, i32),
	},
	bridgeModule: {
		"call": {params: []api.ValueType{i32, i32, i32, i32}, results: []api.ValueType{i64}, call: bridgeCall},
		"take": {params: []api.ValueType{i32}, call: bridgeTake},
	},
}

// unsupported ends the run: a program that uses something that is not simulated
// must not get an answer that looks like one of the simulation.
func unsupported(name string) func(*Guest, mem, []uint64) {
	return func(g *Guest, _ mem, _ []uint64) {
		g.abort(sim.Failure{Kind: sim.FailMisuse, Msg: fmt.Sprintf("the program called %s, which is not simulated", name)})
	}
}

func procExit(g *Guest, _ mem, args []uint64) { g.exit(uint32(args[0])) }

func stringSizes(m mem, list []string, args []uint64) errno {
	size := 0
	for _, s := range list {
		size += len(s) + 1
	}
	return ok(m.putUint32(args[0], uint32(len(list))) && m.putUint32(args[1], uint32(size)))
}

func stringsGet(_ *Guest, m mem, list []string, args []uint64) errno {
	pointers, at := args[0], args[1]
	for i, s := range list {
		if !m.putUint32(pointers+uint64(4*i), uint32(at)) || !m.put(at, append([]byte(s), 0)) {
			return errnoFault
		}
		at += uint64(len(s) + 1)
	}
	return errnoSuccess
}

func clockResGet(_ *Guest, m mem, args []uint64) errno {
	if args[0] > clockMonotonic {
		return errnoInval
	}
	return ok(m.putUint64(args[1], 1))
}

func clockTimeGet(g *Guest, m mem, args []uint64) errno {
	var t int64
	switch args[0] {
	case clockRealtime:
		t = g.ctx.Wall().UnixNano()
	case clockMonotonic:
		t = int64(monotonicStart + g.ctx.Now())
	default:
		return errnoInval
	}
	g.digest.uint64(uint64(t))
	return ok(m.putUint64(args[2], uint64(t)))
}

func randomGet(g *Guest, m mem, args []uint64) errno {
	buf, valid := m.bytes(args[0], args[1])
	if !valid {
		return errnoFault
	}
	if _, err := g.ctx.Rand().Read(buf); err != nil {
		return errnoInval // it never fails
	}
	g.digest.bytes(buf)
	return errnoSuccess
}

// onStandard answers for the descriptors that are always open, and calls fn, if there is
// one.
func onStandard(fn func(*Guest, mem, []uint64) errno) func(*Guest, mem, []uint64) errno {
	return func(g *Guest, m mem, args []uint64) errno {
		switch {
		case args[0] > fdInbox:
			return errnoBadf
		case fn == nil:
			return errnoSuccess
		}
		return fn(g, m, args)
	}
}

// fdSetFlags changes nothing: the runtime only asks for descriptors that do not block.
func fdSetFlags(g *Guest, _ mem, args []uint64) errno {
	if args[0] <= fdInbox {
		return errnoSuccess
	}
	_, code := g.open(args[0])
	return code
}

func fdStat(g *Guest, m mem, args []uint64) errno {
	var kind byte = fileCharacterDevice
	var flags uint16
	switch {
	case args[0] == fdInbox:
		flags = flagNonblock
	case args[0] > fdInbox:
		f, code := g.open(args[0])
		if code != errnoSuccess {
			return code
		}
		if kind = fileDirectory; f.file != nil {
			kind = fileRegular
		}
		if f.append {
			flags = flagAppend
		}
	}
	var b [24]byte
	b[0] = kind
	le := binary.LittleEndian
	le.PutUint16(b[2:], flags)
	le.PutUint64(b[8:], allRights)
	le.PutUint64(b[16:], allRights)
	return ok(m.put(args[1], b[:]))
}

func fdWrite(g *Guest, m mem, args []uint64) errno {
	switch args[0] {
	case fdStdout, fdStderr:
	default:
		return writeFile(g, m, args[0], args[1], args[2], current, args[3])
	}
	n := 0
	code := m.vectors(args[1], args[2], func(buf []byte) bool {
		g.write(int(args[0]), buf)
		n += len(buf)
		return true
	})
	if code != errnoSuccess {
		return code
	}
	return ok(m.putUint32(args[3], uint32(n)))
}

func fdRead(g *Guest, m mem, args []uint64) errno {
	switch args[0] {
	case fdStdin: // is empty
	case fdInbox:
		if len(g.inbox) == 0 {
			return errnoAgain
		}
	default:
		return readFile(g, m, args[0], args[1], args[2], current, args[3])
	}
	n := 0
	code := m.vectors(args[1], args[2], func(buf []byte) bool {
		if args[0] == fdStdin {
			return false
		}
		k := copy(buf, g.inbox)
		g.digest.bytes(buf[:k])
		g.inbox = g.inbox[k:]
		n += k
		return len(g.inbox) > 0
	})
	if code != errnoSuccess {
		return code
	}
	return ok(m.putUint32(args[3], uint32(n)))
}

// subscription is one thing that poll_oneoff waits for.
type subscription struct {
	userdata uint64
	event    byte
	fd       uint32        // of eventRead and eventWrite
	at       time.Duration // of eventClock, on the monotonic clock of the node
}

// pollOneoff is where virtual time passes.
func pollOneoff(g *Guest, m mem, args []uint64) errno {
	in, out, count := args[0], args[1], args[2]
	if count == 0 || count > maxSubscriptions {
		return errnoInval
	}
	raw, valid := m.bytes(in, count*subscriptionSize)
	if !valid {
		return errnoFault
	}
	subs := make([]subscription, count)
	wait := parked{until: never}
	for i := range subs {
		s, code := g.subscription(raw[i*subscriptionSize:])
		if code != errnoSuccess {
			return code
		}
		subs[i] = s
		switch {
		case s.event == eventClock:
			wait.until = min(wait.until, s.at)
		case s.event == eventRead && s.fd == fdInbox:
			wait.inbox = true
		}
	}
	for {
		var events []byte
		for _, s := range subs {
			events = g.appendEvent(events, s)
		}
		if len(events) > 0 {
			return ok(m.put(out, events) && m.putUint32(args[3], uint32(len(events)/eventSize)))
		}
		g.park(wait)
	}
}

func (g *Guest) subscription(b []byte) (subscription, errno) {
	le := binary.LittleEndian
	s := subscription{userdata: le.Uint64(b), event: b[8]}
	switch s.event {
	case eventRead, eventWrite:
		s.fd = le.Uint32(b[16:])
		return s, errnoSuccess
	case eventClock:
	default:
		return s, errnoInval
	}
	now, clock := g.ctx.Now(), le.Uint32(b[16:])
	timeout := time.Duration(min(le.Uint64(b[24:]), uint64(never)))
	if le.Uint16(b[40:])&flagAbstime != 0 {
		// A deadline on the wall clock counts from what the clock shows now.
		start := monotonicStart + now
		if clock == clockRealtime {
			start = time.Duration(g.ctx.Wall().UnixNano())
		}
		timeout -= start // negative if it has passed
	}
	if clock > clockMonotonic {
		return s, errnoInval
	}
	s.at = never
	if timeout < never-now {
		s.at = now + timeout
	}
	return s, errnoSuccess
}

// appendEvent adds the event for s to buf if it has happened.
func (g *Guest) appendEvent(buf []byte, s subscription) []byte {
	var code errno
	var available, flags int
	switch {
	case s.event == eventClock:
		if g.ctx.Now() < s.at {
			return buf
		}
	case s.fd > fdInbox:
		code = errnoBadf
	case s.event == eventRead && s.fd == fdInbox:
		if available = len(g.inbox); available == 0 {
			return buf
		}
	case s.event == eventRead:
		flags = flagHangup
	}
	var e [eventSize]byte
	le := binary.LittleEndian
	le.PutUint64(e[0:], s.userdata)
	le.PutUint16(e[8:], uint16(code))
	e[10] = s.event
	le.PutUint64(e[16:], uint64(available))
	le.PutUint16(e[24:], uint16(flags))
	return append(buf, e[:]...)
}

// bridgeCall runs a host call by name and keeps the answer for bridgeTake.
func bridgeCall(g *Guest, m mem, stack []uint64) {
	name, okName := m.bytes(stack[0], stack[1])
	req, okReq := m.bytes(stack[2], stack[3])
	if !okName || !okReq {
		g.abort(sim.Failure{Kind: sim.FailMisuse, Msg: "a host call with an address outside of the memory"})
	}
	g.digest.bytes(name)
	g.digest.bytes(req)
	// The memory can move or change as soon as the program goes on.
	answer, err := g.handle(string(name), append([]byte{}, req...))
	if err != nil {
		answer = []byte(err.Error())
	}
	g.digest.bytes(answer)
	g.answer = answer
	stack[0] = uint64(len(answer))
	if err != nil {
		stack[0] = ^stack[0]
	}
}

func bridgeTake(g *Guest, m mem, args []uint64) {
	if !m.put(args[0], g.answer) {
		g.abort(sim.Failure{Kind: sim.FailMisuse, Msg: "a host call with an address outside of the memory"})
	}
	g.answer = nil
}

func (g *Guest) handle(name string, req []byte) ([]byte, error) {
	switch name {
	case callFail:
		g.ctx.Failf("%s", req)
		return nil, nil
	case callBuggify:
		if g.ctx.Buggify(string(req)) {
			return []byte{1}, nil
		}
		return nil, nil
	case callSignals:
		g.signals = true
		return nil, nil
	}
	fn, known := g.cfg.Calls[name]
	for i := 0; i < len(g.ext) && !known; i++ {
		fn, known = g.ext[i].Calls()[name]
	}
	if !known {
		return nil, fmt.Errorf("the host does not offer %q: %w", name, errors.ErrUnsupported)
	}
	return fn(g.ctx, g, req)
}

// Host calls that always exist.
const (
	callFail    = "dst.fail"    // reports a broken assertion
	callBuggify = "dst.buggify" // asks whether to take a rare path; the answer is empty for no
	callSignals = "dst.signals" // asks to be told before the program is ended
)

// mem gives access to the memory of the program. Everything outside of it is
// refused.
type mem struct{ api.Memory }

func ok(valid bool) errno {
	if valid {
		return errnoSuccess
	}
	return errnoFault
}

// bytes returns a view that is valid until the program continues.
func (m mem) bytes(at, n uint64) ([]byte, bool) {
	if at+n > uint64(m.Size()) {
		return nil, false
	}
	return m.Read(uint32(at), uint32(n))
}

func (m mem) put(at uint64, b []byte) bool {
	dst, valid := m.bytes(at, uint64(len(b)))
	copy(dst, b)
	return valid
}

func (m mem) putUint32(at uint64, v uint32) bool {
	return m.put(at, binary.LittleEndian.AppendUint32(nil, v))
}

func (m mem) putUint64(at uint64, v uint64) bool {
	return m.put(at, binary.LittleEndian.AppendUint64(nil, v))
}

// vectors calls fn for each buffer of a scattered read or write until it returns
// false.
func (m mem) vectors(at, n uint64, fn func(buf []byte) bool) errno {
	list, valid := m.bytes(at, n*iovecSize)
	if !valid {
		return errnoFault
	}
	for ; len(list) > 0; list = list[iovecSize:] {
		le := binary.LittleEndian
		buf, valid := m.bytes(uint64(le.Uint32(list)), uint64(le.Uint32(list[4:])))
		if !valid {
			return errnoFault
		}
		if !fn(buf) {
			break
		}
	}
	return errnoSuccess
}
