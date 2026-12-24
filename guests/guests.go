// Package guests builds the programs that run on the wasm engine. They live in the
// folders below: ordinary Go programs, compiled when they are first needed.
package guests

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/mananbatraa/deterministic-sim-tester/wasm"
)

// DirVar is the environment variable that names a folder with programs that were
// built before, as <name>.wasm. With it no Go toolchain is needed.
const DirVar = "DST_GUESTS"

const importPath = "github.com/mananbatraa/deterministic-sim-tester/guests/"

// Build compiles the Go program with the given import path or folder to WebAssembly. The
// result depends on the source and on the version of Go, but not on the folder it is in.
func Build(ctx context.Context, pkg string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "dst-guest-")
	if err != nil {
		return nil, fmt.Errorf("guests: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	out := filepath.Join(dir, "guest.wasm")
	cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", out, pkg)
	// Flags that are meant for the tester, such as -race, do not work for wasm.
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(v string) bool {
		return strings.HasPrefix(v, "GOFLAGS=")
	}), "GOOS=wasip1", "GOARCH=wasm", "CGO_ENABLED=0", "GOWASM=")
	if msg, err := cmd.CombinedOutput(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return nil, fmt.Errorf("guests: building %s needs the Go toolchain, or a folder of built programs in %s: %w", pkg, DirVar, err)
		}
		return nil, fmt.Errorf("guests: build %s (this works inside of the repository; elsewhere, set %s to a folder of built programs): %w\n%s", pkg, DirVar, err, msg)
	}
	binary, err := os.ReadFile(out)
	if err != nil {
		return nil, fmt.Errorf("guests: %w", err)
	}
	return binary, nil
}

type loaded struct {
	once   sync.Once
	module *wasm.Module
	err    error
}

var (
	mu      sync.Mutex
	modules = map[string]*loaded{}
)

// Load returns the program guests/<name>. It is built once per process and stays
// loaded, so nobody may close the module.
func Load(name string) (*wasm.Module, error) {
	mu.Lock()
	l := modules[name]
	if l == nil {
		l = &loaded{}
		modules[name] = l
	}
	mu.Unlock()
	l.once.Do(func() { l.module, l.err = load(name) })
	return l.module, l.err
}

func load(name string) (*wasm.Module, error) {
	if !fs.ValidPath(name) || strings.ContainsAny(name, `/\.`) {
		return nil, fmt.Errorf("guests: %q is not the name of a program", name)
	}
	var binary []byte
	var err error
	if dir := os.Getenv(DirVar); dir != "" {
		if binary, err = os.ReadFile(filepath.Join(dir, name+".wasm")); err != nil {
			return nil, fmt.Errorf("guests: %w", err)
		}
	} else if binary, err = Build(context.Background(), importPath+name); err != nil {
		return nil, err
	}
	return Compile(binary)
}

// Compile compiles a program to machine code, which it keeps in the cache folder of the
// user for the next process.
func Compile(binary []byte) (*wasm.Module, error) {
	var o wasm.Options
	if dir, err := os.UserCacheDir(); err == nil {
		o.CacheDir = filepath.Join(dir, "dst", "wasm")
		if err := os.MkdirAll(o.CacheDir, 0o700); err != nil {
			o.CacheDir = "" // slower, but it works
		}
	}
	m, err := wasm.Compile(binary, o)
	if err != nil {
		return nil, fmt.Errorf("guests: %w", err)
	}
	return m, nil
}
