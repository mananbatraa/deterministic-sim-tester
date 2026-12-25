package wasm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/api"
)

// DefaultMemoryLimit is how much memory an instance may use if Options sets
// no limit.
const DefaultMemoryLimit = 256 << 20

const (
	pageSize  = 64 << 10
	maxMemory = 4 << 30
)

// Options say how to compile a module. The zero value is usable.
type Options struct {
	// MemoryLimit is how many bytes of memory each instance may use, rounded
	// down to pages of 64 KiB. A Go program that needs more ends with "out of
	// memory". Zero means DefaultMemoryLimit.
	MemoryLimit int64
	// CacheDir keeps machine code between processes, because compiling a Go
	// program takes a second or more. Nobody else may be able to write there. Empty
	// means no cache.
	CacheDir string
	// Interpret runs the program in wazero's interpreter instead of compiling it to
	// machine code. That is much slower and gives the same results, except that it ends
	// a program with more than about 2000 nested calls. It is what happens anyway on
	// processors for which wazero has no compiler.
	Interpret bool
}

// Module is a compiled program. Any number of runs can use it at the same time.
type Module struct {
	runtime wazero.Runtime
	cache   wazero.CompilationCache // nil if there is none
	code    wazero.CompiledModule
	hash    string
}

// Compile prepares a program that was built with GOOS=wasip1 GOARCH=wasm.
func Compile(binary []byte, o Options) (_ *Module, err error) {
	limit := o.MemoryLimit
	if limit == 0 {
		limit = DefaultMemoryLimit
	}
	if limit < pageSize || limit > maxMemory {
		return nil, fmt.Errorf("wasm: a memory limit of %d bytes is not between %d and %d", limit, int64(pageSize), int64(maxMemory))
	}
	ctx := context.Background()
	cfg := wazero.NewRuntimeConfig()
	if o.Interpret {
		cfg = wazero.NewRuntimeConfigInterpreter()
	}
	cfg = cfg.WithMemoryLimitPages(uint32(limit / pageSize))
	metered, err := meter(binary) // or nothing could stop an endless loop
	if err != nil {
		return nil, fmt.Errorf("wasm: compile: %w", err)
	}

	m := &Module{}
	defer func() {
		if err != nil {
			err = errors.Join(err, m.Close())
		}
	}()
	if o.CacheDir != "" {
		if m.cache, err = wazero.NewCompilationCacheWithDir(o.CacheDir); err != nil {
			return nil, fmt.Errorf("wasm: open the cache: %w", err)
		}
		cfg = cfg.WithCompilationCache(m.cache)
	}
	m.runtime = wazero.NewRuntimeWithConfig(ctx, cfg)
	if m.code, err = m.runtime.CompileModule(ctx, metered); err != nil {
		return nil, fmt.Errorf("wasm: compile: %w", err)
	}
	sum := sha256.Sum256(binary)
	m.hash = hex.EncodeToString(sum[:])
	if err := m.checkExports(); err != nil {
		return nil, err
	}
	if err := m.addHost(ctx); err != nil {
		return nil, err
	}
	return m, nil
}

// Hash returns the SHA-256 of the program. A seed only leads to the same execution
// with the same program, and another version of Go builds another one.
func (m *Module) Hash() string { return m.hash }

// Close frees the machine code. No run may use the module any more.
func (m *Module) Close() error {
	ctx := context.Background()
	var errs []error
	if m.runtime != nil {
		errs = append(errs, m.runtime.Close(ctx))
	}
	if m.cache != nil {
		errs = append(errs, m.cache.Close(ctx))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("wasm: close: %w", err)
	}
	return nil
}

func (m *Module) checkExports() error {
	start, ok := m.code.ExportedFunctions()[startFunction]
	if !ok || len(start.ParamTypes()) > 0 || len(start.ResultTypes()) > 0 {
		return fmt.Errorf("wasm: not a program: there is no function %s; build package main with GOOS=wasip1 GOARCH=wasm", startFunction)
	}
	if _, ok := m.code.ExportedMemories()["memory"]; !ok {
		return errors.New("wasm: the program does not export its memory")
	}
	return nil
}

// addHost defines the functions that the program imports. Those of WASI that are
// not simulated end the run when they are called.
func (m *Module) addHost(ctx context.Context) error {
	builders := map[string]wazero.HostModuleBuilder{}
	var names []string
	for _, def := range m.code.ImportedFunctions() {
		module, name, _ := def.Import()
		known, ok := hostModules[module]
		if !ok {
			return fmt.Errorf("wasm: the program imports %s from the unknown module %q", name, module)
		}
		b := builders[module]
		if b == nil {
			b = m.runtime.NewHostModuleBuilder(module)
			builders[module] = b
			names = append(names, module)
		}
		fn, ok := known[name]
		switch {
		case !ok && module == wasiModule:
			fn = hostFunc{params: def.ParamTypes(), results: def.ResultTypes(), call: unsupported(name)}
		case !ok:
			return fmt.Errorf("wasm: the program imports %q from %q, which this version does not have", name, module)
		case !slices.Equal(fn.params, def.ParamTypes()) || !slices.Equal(fn.results, def.ResultTypes()):
			return fmt.Errorf("wasm: the program imports %s.%s with the wrong type %s", module, name, signature(def))
		}
		b.NewFunctionBuilder().WithGoModuleFunction(fn.export(name), fn.params, fn.results).Export(name)
	}
	for _, name := range names {
		if _, err := builders[name].Instantiate(ctx); err != nil {
			return fmt.Errorf("wasm: define the host module %s: %w", name, err)
		}
	}
	return nil
}

func signature(def api.FunctionDefinition) string {
	list := func(types []api.ValueType) string {
		names := make([]string, len(types))
		for i, t := range types {
			names[i] = api.ValueTypeName(t)
		}
		return "(" + strings.Join(names, ", ") + ")"
	}
	return list(def.ParamTypes()) + " -> " + list(def.ResultTypes())
}
