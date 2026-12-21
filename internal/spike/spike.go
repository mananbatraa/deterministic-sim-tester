// Package spike is the proof of concept behind the wasm engine: it runs a Go
// program compiled to wasip1 under wazero with a virtual clock, a virtual
// sleep that only advances that clock, and a seeded random source. The real
// engine lives in package wasm; this package stays as a small, readable
// reference and a regression test for the idea.
package spike

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tetratelabs/wazero"
	"github.com/tetratelabs/wazero/imports/wasi_snapshot_preview1"
	"github.com/tetratelabs/wazero/sys"

	"github.com/mananbatraa/deterministic-sim-tester/sim/rng"
)

// Epoch is the virtual wall-clock time at which every run starts.
var Epoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

// Result is what one run of a guest produced.
type Result struct {
	Stdout  string
	Virtual time.Duration // virtual time that passed inside the guest
	Wall    time.Duration // real time the run took
}

// Run executes the wasm module once with the given seed.
func Run(ctx context.Context, wasm []byte, seed uint64) (_ Result, err error) {
	r := wazero.NewRuntimeWithConfig(ctx, wazero.NewRuntimeConfigInterpreter())
	defer func() {
		if cerr := r.Close(ctx); cerr != nil && err == nil {
			err = fmt.Errorf("spike: close runtime: %w", cerr)
		}
	}()
	wasi_snapshot_preview1.MustInstantiate(ctx, r)

	start := Epoch.UnixNano()
	now := start
	var out bytes.Buffer
	cfg := wazero.NewModuleConfig().
		WithStdout(&out).
		WithStderr(&out).
		WithRandSource(rng.New(seed)).
		WithWalltime(func() (int64, int32) { return now / 1e9, int32(now % 1e9) }, sys.ClockResolution(1)).
		WithNanotime(func() int64 { return now }, sys.ClockResolution(1)).
		WithNanosleep(func(ns int64) { now += ns })

	t0 := time.Now()
	mod, ierr := r.InstantiateWithConfig(ctx, wasm, cfg)
	if mod != nil {
		_ = mod.Close(ctx)
	}
	res := Result{Stdout: out.String(), Virtual: time.Duration(now - start), Wall: time.Since(t0)}
	if ierr != nil {
		var ee *sys.ExitError
		if errors.As(ierr, &ee) && ee.ExitCode() == 0 {
			return res, nil
		}
		return res, fmt.Errorf("spike: run guest: %w", ierr)
	}
	return res, nil
}
