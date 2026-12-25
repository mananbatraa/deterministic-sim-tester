// Package guests builds the programs that run on the wasm engine. They live in the
// folders below: ordinary Go programs, compiled when they are first needed.
//
// A folder can be a module of its own. That keeps what a program needs out of the module of the simulator, for
// example a newer version of Go, and the path of its module can place it inside of another project, so that it
// may import the internal packages there. Such a folder can have more than one version of its program: with a file
// old.mod next to go.mod, which asks for other versions of what the program uses, name@old is a program, too.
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

const (
	modulePath = "github.com/mananbatraa/deterministic-sim-tester"
	importPath = modulePath + "/guests/"
)

// Build compiles the Go program with the given import path or folder to WebAssembly. The
// result depends on the source and on the version of Go, but not on the folder it is in.
// A folder with a go.mod of its own is built as a module.
func Build(ctx context.Context, pkg string) ([]byte, error) {
	if _, err := os.Stat(filepath.Join(pkg, "go.mod")); err == nil {
		return build(ctx, pkg, "", ".")
	}
	return build(ctx, "", "", pkg)
}

// build runs the go command in a folder with another go.mod. Empty means the current folder and the usual file.
func build(ctx context.Context, in, modfile, pkg string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "dst-guest-")
	if err != nil {
		return nil, fmt.Errorf("guests: %w", err)
	}
	defer func() { _ = os.RemoveAll(dir) }()
	out := filepath.Join(dir, "guest.wasm")
	args := []string{"build", "-trimpath", "-buildvcs=false", "-ldflags=-s -w", "-o", out}
	if modfile != "" {
		args = append(args, "-modfile="+modfile)
	}
	cmd := exec.CommandContext(ctx, "go", append(args, pkg)...)
	cmd.Dir = in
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

// Load returns the program guests/<name>, or its other version <name>@<version>. It is built once per process and stays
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
	base, version, other := strings.Cut(name, "@")
	if !fs.ValidPath(name) || strings.ContainsAny(name, `/\.`) || base == "" || other && (version == "" || strings.Contains(version, "@")) {
		return nil, fmt.Errorf("guests: %q is not the name of a program", name)
	}
	var binary []byte
	var err error
	if dir := os.Getenv(DirVar); dir != "" {
		if binary, err = os.ReadFile(filepath.Join(dir, name+".wasm")); err != nil {
			return nil, fmt.Errorf("guests: %w", err)
		}
	} else if binary, err = buildNamed(context.Background(), name); err != nil {
		return nil, err
	}
	return Compile(binary)
}

// buildNamed builds the program of [Load] from its source.
func buildNamed(ctx context.Context, name string) ([]byte, error) {
	name, version, other := strings.Cut(name, "@")
	if !other {
		return Build(ctx, locate(name))
	}
	folder := locate(name)
	if !filepath.IsAbs(folder) {
		return nil, fmt.Errorf("guests: %s is not a module of its own, so it has no version %q", name, version)
	}
	return build(ctx, folder, version+".mod", ".")
}

// locate returns what to build for the program guests/<name>: its folder if that is a module of its own, and
// its import path otherwise.
func locate(name string) string {
	root, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", modulePath).Output()
	if err == nil {
		dir := filepath.Join(strings.TrimSpace(string(root)), "guests", name)
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
	}
	return importPath + name // if something is wrong, building it says what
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
