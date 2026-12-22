package sim

import (
	"cmp"
	"slices"

	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// FaultID identifies one injected fault. IDs count up from 1 and are never
// reused within a run.
type FaultID uint64

type activeFault struct {
	id   FaultID
	name string
}

// BeginFault records in the trace that a fault which lasts for a while began,
// and returns the ID that ends it. It only keeps the books: the network, disk
// or clock that injects the fault does the damage. detail describes the fault
// for a reader of the trace and must be deterministic.
func (s *Sim) BeginFault(name, detail string) FaultID {
	s.lastFault++
	id := s.lastFault
	s.faults = append(s.faults, activeFault{id, name}) // IDs only grow, so this stays sorted
	s.emit(trace.Event{
		Kind: trace.KindFaultStart, Node: trace.NoNode, Peer: trace.NoNode,
		Ref: uint64(id), Name: name, Detail: detail,
	})
	return id
}

// EndFault records that a fault ended. It reports false if there is no active
// fault with that ID.
func (s *Sim) EndFault(id FaultID) bool {
	i, ok := slices.BinarySearchFunc(s.faults, id, func(f activeFault, id FaultID) int {
		return cmp.Compare(f.id, id)
	})
	if !ok {
		return false
	}
	name := s.faults[i].name
	s.faults = slices.Delete(s.faults, i, i+1)
	s.emit(trace.Event{
		Kind: trace.KindFaultEnd, Node: trace.NoNode, Peer: trace.NoNode,
		Ref: uint64(id), Name: name,
	})
	return true
}

// ActiveFaults returns how many faults have begun and not ended.
func (s *Sim) ActiveFaults() int { return len(s.faults) }
