// Command files does random things with files and prints what happens. It uses nothing but
// the standard library, so that a test can compare the simulated files with real ones.
//
//	files DIR SEED STEPS
package main

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
)

func main() {
	dir := os.Args[1]
	seed, _ := strconv.ParseUint(os.Args[2], 10, 64)
	steps, _ := strconv.Atoi(os.Args[3])
	r := rand.New(rand.NewPCG(seed, 1))
	names := []string{"a", "b", "c", "d"}
	var open []*os.File
	flags := []int{
		os.O_RDONLY, os.O_RDWR, os.O_WRONLY, os.O_RDWR | os.O_CREATE, os.O_WRONLY | os.O_CREATE | os.O_APPEND,
		os.O_RDWR | os.O_CREATE | os.O_TRUNC, os.O_RDWR | os.O_CREATE | os.O_EXCL, os.O_RDWR | os.O_APPEND, os.O_WRONLY | os.O_TRUNC,
	}
	for step := range steps {
		name := filepath.Join(dir, names[r.IntN(len(names))])
		other := filepath.Join(dir, names[r.IntN(len(names))])
		n, off := r.IntN(2000), int64(r.IntN(3000))
		data := make([]byte, n)
		for i := range data {
			data[i] = byte(r.IntN(256))
		}
		var f *os.File
		which := -1
		if len(open) > 0 {
			which = r.IntN(len(open))
			f = open[which]
		}
		op, extra := r.IntN(20), r.IntN(len(flags))
		var out any
		var err error
		switch {
		case op == 0 || f == nil && op > 6:
			op = 0
			if f, err = os.OpenFile(name, flags[extra], 0o600); err == nil {
				open = append(open, f)
			}
			out = extra
		case op == 1:
			err = os.Remove(name)
		case op == 2:
			err = os.Rename(name, other)
			out = other[len(dir):]
		case op == 3:
			var b []byte
			b, err = os.ReadFile(name)
			out = sum(b)
		case op == 4:
			var st fs.FileInfo
			if st, err = os.Stat(name); err == nil {
				out = fmt.Sprint(st.Name(), st.Size(), st.IsDir(), st.Mode().IsRegular())
			}
		case op == 5:
			var list []fs.DirEntry
			list, err = os.ReadDir(dir)
			out = fmt.Sprint(list)
		case op == 6:
			err = os.Truncate(name, off)
		case op <= 9:
			out, err = f.Write(data)
		case op == 10:
			out, err = f.WriteAt(data, off)
		case op == 11:
			n, e := f.Read(data)
			out, err = sum(data[:n]), e
		case op == 12:
			n, e := f.ReadAt(data, off)
			out, err = sum(data[:n]), e
		case op <= 14:
			out, err = f.Seek(off-1500, extra%3)
		case op == 15:
			err = f.Truncate(off)
		case op == 16:
			var st fs.FileInfo
			if st, err = f.Stat(); err == nil {
				out = st.Size()
			}
		case op == 17:
			err = f.Sync()
		case op == 18:
			var b []byte
			b, err = io.ReadAll(f)
			out = sum(b)
		case op == 19:
			err = f.Close()
			open = append(open[:which], open[which+1:]...)
		}
		fmt.Println(step, op, name[len(dir):], which, out, kind(err))
	}
}

func sum(b []byte) string {
	h := uint32(1)
	for _, c := range b {
		h = h*31 + uint32(c)
	}
	return fmt.Sprintf("%d bytes %x", len(b), h)
}

// kind names what is the same about an error on every system.
func kind(err error) string {
	for _, k := range []error{fs.ErrNotExist, fs.ErrExist, io.EOF, fs.ErrClosed} {
		if errors.Is(err, k) {
			return k.Error()
		}
	}
	if err != nil {
		return "another error"
	}
	return "ok"
}
