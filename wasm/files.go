package wasm

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/mananbatraa/deterministic-sim-tester/internal/canon"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
)

// Files. The disk of a node is one flat directory, which the program sees as
// Config.Dir. Its parents exist too, and are empty otherwise.
//
// Everything works on the page cache and takes no time, except for a sync: like the
// system call on Linux, it returns when the disk is done. As a program for wasm has
// one thread, all of its goroutines wait for that.

const (
	maxFiles = 1024

	fileDirectory = 3
	fileRegular   = 4

	openCreate    = 1
	openDirectory = 2
	openExclusive = 4
	openTruncate  = 8

	flagAppend = 1 // of a file descriptor

	rightRead  = 1 << 1
	rightWrite = 1 << 6

	seekStart, seekCurrent, seekEnd = 0, 1, 2
)

// inode is a file that is open at least once. All descriptors of a file share it, so
// that they follow when it is renamed.
type inode struct {
	name string
	// A file that was removed lives on in data until it is closed.
	removed bool
	data    []byte
}

// openFile is what a file descriptor stands for.
type openFile struct {
	file        *inode   // nil for a directory
	dir         string   // the path of a directory
	entries     []string // what is in it
	pos         int64
	read, write bool
	append      bool
}

// open returns what is open as descriptor fd.
func (g *Guest) open(fd uint64) (*openFile, errno) {
	if fd < fdFirstFile || fd-fdFirstFile >= uint64(len(g.files)) || g.files[fd-fdFirstFile] == nil {
		return nil, errnoBadf
	}
	return g.files[fd-fdFirstFile], errnoSuccess
}

// regular is like open, but refuses directories.
func (g *Guest) regular(fd uint64) (*openFile, errno) {
	f, code := g.open(fd)
	if code == errnoSuccess && f.file == nil {
		return nil, errnoIsdir
	}
	return f, code
}

// place is what a path can mean.
type place uint8

const (
	outside   place = iota // nothing is there, and nothing can be
	directory              // Config.Dir or one of its parents
	inside                 // a file in Config.Dir may be there
)

// resolve finds out what a path means that is relative to the directory dirFD.
func (g *Guest) resolve(m mem, dirFD, at, n uint64) (full, name string, p place, code errno) {
	raw, valid := m.bytes(at, n)
	if !valid {
		return "", "", outside, errnoFault
	}
	base := "/"
	// Without files the Go runtime knows no directory and passes -1.
	if g.cfg.Dir != "" && dirFD != fdRoot {
		f, code := g.open(dirFD)
		switch {
		case code != errnoSuccess:
			return "", "", outside, code
		case f.file != nil:
			return "", "", outside, errnoNotdir
		}
		base = f.dir
	}
	full = path.Join(base, string(raw))
	switch dir, last := path.Split(full); {
	case g.cfg.Dir == "":
	case full == "/", full == g.cfg.Dir, strings.HasPrefix(g.cfg.Dir, full+"/"):
		return full, "", directory, errnoSuccess
	case path.Clean(dir) == g.cfg.Dir:
		return full, last, inside, errnoSuccess
	}
	return full, "", outside, errnoSuccess
}

// refuse ends the run because of a change that the simulated disk cannot make. It does
// not return.
func (g *Guest) refuse(what, full string) {
	why := "it has no files; see Config.Dir"
	if g.cfg.Dir != "" {
		why = "only files directly in " + g.cfg.Dir + " are simulated"
	}
	g.abort(sim.Failure{Kind: sim.FailMisuse, Msg: fmt.Sprintf("the program wants to %s %s, but %s", what, full, why)})
}

// diskError translates an error of the disk. It does not return if the run cannot go
// on.
func (g *Guest) diskError(err error) errno {
	switch {
	case err == nil:
		return errnoSuccess
	case errors.Is(err, sim.ErrCrashed):
		g.unwind()
	case errors.Is(err, sim.ErrNoDisk):
		g.abort(sim.Failure{Kind: sim.FailMisuse, Msg: "the program uses files: " + sim.ErrNoDisk.Error(), Err: err})
	case errors.Is(err, fs.ErrNotExist):
		return errnoNoent
	case errors.Is(err, fs.ErrExist):
		return errnoExist
	case errors.Is(err, disk.ErrNoSpace):
		return errnoNospc
	case errors.Is(err, disk.ErrInvalid):
		return errnoInval
	}
	return errnoIO
}

func (g *Guest) exists(name string) bool {
	_, found := slices.BinarySearch(g.ctx.Disk().List(), name)
	return found
}

// inodeOf returns the file called name if it is open, or nil.
func (g *Guest) inodeOf(name string) *inode {
	for _, f := range g.files {
		if f != nil && f.file != nil && !f.file.removed && f.file.name == name {
			return f.file
		}
	}
	return nil
}

// replace carries out op, after which the file called name is gone. If it is open, its
// content is kept for those who have it open.
func (g *Guest) replace(name string, op func() error) errno {
	node := g.inodeOf(name)
	var data []byte
	if node != nil {
		var err error
		if data, err = g.ctx.Disk().ReadFile(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return g.diskError(err)
		}
	}
	if err := op(); err != nil {
		return g.diskError(err)
	}
	if node != nil {
		node.removed, node.data = true, data
	}
	return errnoSuccess
}

func pathOpen(g *Guest, m mem, args []uint64) errno {
	flags, rights, fdFlags := args[4], args[5], args[7]
	full, name, p, code := g.resolve(m, args[0], args[2], args[3])
	if code != errnoSuccess {
		return code
	}
	f := &openFile{read: rights&rightRead != 0, write: rights&rightWrite != 0, append: fdFlags&flagAppend != 0}
	switch p {
	case outside:
		if flags&openCreate != 0 {
			g.refuse("create", full)
		}
		return errnoNoent
	case directory:
		if flags&(openCreate|openTruncate) != 0 || f.write {
			return errnoIsdir
		}
		f.dir = full
	case inside:
		exists := g.exists(name)
		var err error
		switch {
		case !exists && flags&openCreate == 0:
			return errnoNoent
		case exists && flags&openCreate != 0 && flags&openExclusive != 0:
			return errnoExist
		case flags&openDirectory != 0:
			return errnoNotdir
		case !exists:
			err = g.ctx.Disk().Create(name)
		case flags&openTruncate != 0:
			err = g.ctx.Disk().Truncate(name, 0)
		}
		if err != nil {
			return g.diskError(err)
		}
		if f.file = g.inodeOf(name); f.file == nil {
			f.file = &inode{name: name}
		}
	}
	i := slices.Index(g.files, nil)
	if i < 0 {
		if i = len(g.files); i == maxFiles {
			return errnoMfile
		}
		g.files = append(g.files, nil)
	}
	g.files[i] = f
	return ok(m.putUint32(args[8], uint32(i+fdFirstFile)))
}

func fdClose(g *Guest, m mem, args []uint64) errno {
	if args[0] < fdFirstFile {
		return onStandard(nil)(g, m, args)
	}
	if _, code := g.open(args[0]); code != errnoSuccess {
		return code
	}
	g.files[args[0]-fdFirstFile] = nil
	return errnoSuccess
}

// size returns the length of a file.
func (g *Guest) size(node *inode) (int64, errno) {
	if node.removed {
		return int64(len(node.data)), errnoSuccess
	}
	n, err := g.ctx.Disk().Size(node.name)
	return n, g.diskError(err)
}

// setSize cuts a file off or adds zeros.
func (g *Guest) setSize(node *inode, size int64) errno {
	switch {
	case !node.removed:
		return g.diskError(g.ctx.Disk().Truncate(node.name, size))
	case size > disk.DefaultCapacity:
		return errnoNospc
	}
	kept := node.data[:min(size, int64(len(node.data)))]
	kept = append(kept, make([]byte, size-int64(len(kept)))...)
	node.data = kept
	return errnoSuccess
}

func (g *Guest) readAt(node *inode, p []byte, off int64) (int, errno) {
	if node.removed {
		return copy(p, node.data[min(off, int64(len(node.data))):]), errnoSuccess
	}
	n, err := g.ctx.Disk().ReadAt(node.name, p, off)
	if errors.Is(err, io.EOF) {
		err = nil
	}
	return n, g.diskError(err)
}

func (g *Guest) writeAt(node *inode, p []byte, off int64) (int, errno) {
	if node.removed {
		if end := off + int64(len(p)); end > int64(len(node.data)) {
			if code := g.setSize(node, end); code != errnoSuccess {
				return 0, code
			}
		}
		return copy(node.data[off:], p), errnoSuccess
	}
	n, err := g.ctx.Disk().WriteAt(node.name, p, off)
	if n > 0 {
		return n, errnoSuccess // the program writes the rest, and that fails again
	}
	return n, g.diskError(err)
}

// transfer calls op for each buffer of a list, for successive parts of a file from off
// on, and returns how many bytes it did.
func transfer(m mem, list, count uint64, off int64, op func([]byte, int64) (int, errno)) (int, errno) {
	n, result := 0, errnoSuccess
	code := m.vectors(list, count, func(buf []byte) bool {
		if len(buf) == 0 {
			return true
		}
		k, code := op(buf, off+int64(n))
		n, result = n+k, code
		return code == errnoSuccess && k == len(buf)
	})
	if code != errnoSuccess {
		return 0, code
	}
	if n > 0 {
		return n, errnoSuccess
	}
	return 0, result
}

// current is the offset that stands for the position of a descriptor.
const current = -1

func readFile(g *Guest, m mem, fd, list, count uint64, off int64, result uint64) errno {
	f, code := g.regular(fd)
	switch {
	case code != errnoSuccess:
		return code
	case !f.read:
		return errnoBadf
	}
	at := off
	if off == current {
		at = f.pos
	}
	n, code := transfer(m, list, count, at, func(p []byte, off int64) (int, errno) {
		k, code := g.readAt(f.file, p, off)
		g.digest.bytes(p[:k])
		return k, code
	})
	if code != errnoSuccess {
		return code
	}
	if off == current {
		f.pos += int64(n)
	}
	return ok(m.putUint32(result, uint32(n)))
}

func writeFile(g *Guest, m mem, fd, list, count uint64, off int64, result uint64) errno {
	f, code := g.regular(fd)
	switch {
	case code != errnoSuccess:
		return code
	case !f.write:
		return errnoBadf
	}
	at := off
	switch {
	case f.append:
		if at, code = g.size(f.file); code != errnoSuccess {
			return code
		}
	case off == current:
		at = f.pos
	}
	n, code := transfer(m, list, count, at, func(p []byte, off int64) (int, errno) {
		g.digest.bytes(p)
		return g.writeAt(f.file, p, off)
	})
	if code != errnoSuccess {
		return code
	}
	if off == current {
		f.pos = at + int64(n)
	}
	return ok(m.putUint32(result, uint32(n)))
}

func fdPread(g *Guest, m mem, args []uint64) errno {
	if int64(args[3]) < 0 {
		return errnoInval
	}
	return readFile(g, m, args[0], args[1], args[2], int64(args[3]), args[4])
}

func fdPwrite(g *Guest, m mem, args []uint64) errno {
	if int64(args[3]) < 0 {
		return errnoInval
	}
	return writeFile(g, m, args[0], args[1], args[2], int64(args[3]), args[4])
}

func fdSeek(g *Guest, m mem, args []uint64) errno {
	if args[0] < fdFirstFile {
		return onStandard(func(*Guest, mem, []uint64) errno { return errnoSpipe })(g, m, args)
	}
	f, code := g.regular(args[0])
	if code != errnoSuccess {
		return code
	}
	pos := int64(args[1])
	switch args[2] {
	case seekStart:
	case seekCurrent:
		pos += f.pos
	case seekEnd:
		size, code := g.size(f.file)
		if code != errnoSuccess {
			return code
		}
		pos += size
	default:
		return errnoInval
	}
	if pos < 0 {
		return errnoInval
	}
	f.pos = pos
	return ok(m.putUint64(args[3], uint64(pos)))
}

func fdSetSize(g *Guest, _ mem, args []uint64) errno {
	f, code := g.regular(args[0])
	switch size := int64(args[1]); {
	case code != errnoSuccess:
		return code
	case !f.write || size < 0:
		return errnoInval
	default:
		return g.setSize(f.file, size)
	}
}

// fdSync waits for the disk, and the whole program with it.
func fdSync(g *Guest, m mem, args []uint64) errno {
	if args[0] < fdFirstFile {
		return onStandard(nil)(g, m, args)
	}
	f, code := g.open(args[0])
	if code != errnoSuccess {
		return code
	}
	finished := false
	var result error
	done := func(ctx sim.Context, err error) {
		finished, result = true, err
		if !g.ended {
			g.resume(ctx)
		}
	}
	switch {
	case f.file != nil && f.file.removed, f.file == nil && f.dir != g.cfg.Dir:
		return errnoSuccess // there is nothing that could get lost
	case f.file != nil:
		g.ctx.Disk().Sync(f.file.name, done)
	default:
		g.ctx.Disk().SyncDir(done)
	}
	for !finished {
		g.park(parked{until: never, disk: true})
	}
	return g.diskError(result)
}

// putStat writes what is known about a file. There are no times.
func putStat(m mem, at uint64, kind byte, full string, size int64) errno {
	var b [64]byte
	le := binary.LittleEndian
	le.PutUint64(b[8:], canon.Hash64([]byte(full))) // identifies the file
	b[16] = kind
	le.PutUint64(b[24:], 1)
	le.PutUint64(b[32:], uint64(size))
	return ok(m.put(at, b[:]))
}

func fdFilestat(g *Guest, m mem, args []uint64) errno {
	if args[0] < fdFirstFile {
		return onStandard(func(_ *Guest, m mem, args []uint64) errno {
			return putStat(m, args[1], fileCharacterDevice, "", 0)
		})(g, m, args)
	}
	f, code := g.open(args[0])
	switch {
	case code != errnoSuccess:
		return code
	case f.file == nil:
		return putStat(m, args[1], fileDirectory, f.dir, 0)
	}
	size, code := g.size(f.file)
	if code != errnoSuccess {
		return code
	}
	return putStat(m, args[1], fileRegular, path.Join(g.cfg.Dir, f.file.name), size)
}

func pathFilestat(g *Guest, m mem, args []uint64) errno {
	full, name, p, code := g.resolve(m, args[0], args[2], args[3])
	switch {
	case code != errnoSuccess:
		return code
	case p == directory:
		return putStat(m, args[4], fileDirectory, full, 0)
	case p == outside || !g.exists(name):
		return errnoNoent
	}
	size, err := g.ctx.Disk().Size(name)
	if err != nil {
		return g.diskError(err)
	}
	return putStat(m, args[4], fileRegular, full, size)
}

func pathMkdir(g *Guest, m mem, args []uint64) errno {
	full, name, p, code := g.resolve(m, args[0], args[1], args[2])
	switch {
	case code != errnoSuccess:
		return code
	case p == directory, p == inside && g.exists(name):
		return errnoExist
	}
	g.refuse("make the directory", full)
	return errnoNoent
}

func pathRmdir(g *Guest, m mem, args []uint64) errno {
	_, name, p, code := g.resolve(m, args[0], args[1], args[2])
	switch {
	case code != errnoSuccess:
		return code
	case p == directory:
		return errnoBusy
	case p == inside && g.exists(name):
		return errnoNotdir
	}
	return errnoNoent
}

func pathUnlink(g *Guest, m mem, args []uint64) errno {
	_, name, p, code := g.resolve(m, args[0], args[1], args[2])
	switch {
	case code != errnoSuccess:
		return code
	case p == directory:
		return errnoIsdir
	case p == outside || !g.exists(name):
		return errnoNoent
	}
	return g.replace(name, func() error { return g.ctx.Disk().Remove(name) })
}

func pathRename(g *Guest, m mem, args []uint64) errno {
	_, from, p, code := g.resolve(m, args[0], args[1], args[2])
	if code != errnoSuccess {
		return code
	}
	full, to, q, code := g.resolve(m, args[3], args[4], args[5])
	switch {
	case code != errnoSuccess:
		return code
	case p == directory:
		return errnoBusy
	case p == outside || !g.exists(from):
		return errnoNoent
	case q == directory:
		return errnoIsdir
	case q == outside:
		g.refuse("rename a file to", full)
	case from == to:
		return errnoSuccess
	}
	moved := g.inodeOf(from)
	code = g.replace(to, func() error { return g.ctx.Disk().Rename(from, to) })
	if code == errnoSuccess && moved != nil {
		moved.name = to
	}
	return code
}

// list returns what is in a directory. A parent of Config.Dir has only the next one on
// the way there.
func (g *Guest) list(dir string) (names []string, kind byte) {
	if dir == g.cfg.Dir {
		return g.ctx.Disk().List(), fileRegular
	}
	next, _, _ := strings.Cut(strings.TrimPrefix(g.cfg.Dir[len(dir):], "/"), "/")
	return []string{next}, fileDirectory
}

func fdReaddir(g *Guest, m mem, args []uint64) errno {
	f, code := g.open(args[0])
	switch {
	case code != errnoSuccess:
		return code
	case f.file != nil:
		return errnoNotdir
	}
	buf, valid := m.bytes(args[1], args[2])
	if !valid {
		return errnoFault
	}
	names, kind := g.list(f.dir)
	first := args[3]
	if first == 0 { // later calls go on with the same list, or they would miss something
		f.entries = names
	}
	var out []byte
	le := binary.LittleEndian
	for i := first; i < uint64(len(f.entries)) && len(out) < len(buf); i++ {
		name := f.entries[i]
		out = le.AppendUint64(out, i+1)
		out = le.AppendUint64(out, canon.Hash64([]byte(path.Join(f.dir, name))))
		out = le.AppendUint32(out, uint32(len(name)))
		out = append(out, kind, 0, 0, 0)
		out = append(out, name...)
	}
	n := copy(buf, out)
	g.digest.bytes(buf[:n])
	return ok(m.putUint32(args[4], uint32(n)))
}

// fdPrestat tells the Go runtime at the start which directories are open: "/" as
// descriptor fdRoot, if there are files at all.
func fdPrestat(g *Guest, m mem, args []uint64) errno {
	switch {
	case g.cfg.Dir == "" || args[0] > fdRoot:
		return errnoBadf
	case args[0] != fdRoot:
		return errnoNotdir
	}
	const kind, length = 0, 1
	return ok(m.putUint32(args[1], kind) && m.putUint32(args[1]+4, length))
}

func fdPrestatName(g *Guest, m mem, args []uint64) errno {
	if g.cfg.Dir == "" || args[0] != fdRoot || args[2] < 1 {
		return errnoBadf
	}
	return ok(m.put(args[1], []byte("/")))
}
