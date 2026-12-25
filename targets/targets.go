// Package targets lists the systems that dst can test out of the box.
package targets

import (
	"fmt"
	"slices"
	"strings"

	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets/abd"
	"github.com/mananbatraa/deterministic-sim-tester/targets/dcache"
	"github.com/mananbatraa/deterministic-sim-tester/targets/election"
	"github.com/mananbatraa/deterministic-sim-tester/targets/httpkv"
	"github.com/mananbatraa/deterministic-sim-tester/targets/lease"
	"github.com/mananbatraa/deterministic-sim-tester/targets/pingpong"
	"github.com/mananbatraa/deterministic-sim-tester/targets/pool"
	"github.com/mananbatraa/deterministic-sim-tester/targets/raftkv"
	"github.com/mananbatraa/deterministic-sim-tester/targets/register"
	"github.com/mananbatraa/deterministic-sim-tester/targets/wal"
)

// All returns every target, sorted by name.
func All() []target.Target {
	return []target.Target{
		abd.Target(), dcache.Target(), election.Target(), httpkv.Target(), lease.Target(), pingpong.Target(), pool.Target(), raftkv.Target(), register.Target(), wal.Target(),
	}
}

// Find returns the target with the given name.
func Find(name string) (*target.Target, error) {
	all := All()
	i := slices.IndexFunc(all, func(t target.Target) bool { return t.Name == name })
	if i < 0 {
		names := make([]string, len(all))
		for i, t := range all {
			names[i] = t.Name
		}
		return nil, fmt.Errorf("targets: no target %q, only %s", name, strings.Join(names, ", "))
	}
	return &all[i], nil
}
