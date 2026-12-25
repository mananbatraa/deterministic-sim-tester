package dcache

import (
	"strconv"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/lincheck"
	"github.com/mananbatraa/deterministic-sim-tester/targets/dcache/report"
)

// cache is the model of a store of which nobody knows what is in it at the beginning: whatever has survived the
// trouble before. It allows everything for operations during that trouble, which are recorded under keys of
// their own, and for values that expire.
func cache() lincheck.Model {
	return lincheck.Model{
		Name:    "cache with unknown content",
		Actions: []history.Action{history.Read, history.Write, history.Delete},
		Init:    func() lincheck.State { return cell{} },
	}
}

// cell is one value. Everything is possible until it is known.
type cell struct {
	known, present bool
	value          string
}

// Step implements lincheck.State.
func (c cell) Step(call history.Call, reply *history.Reply) (lincheck.State, bool) {
	if key, inTrouble := report.Key(call.Key); inTrouble || report.KindOf(key) == report.Brief {
		return c, true
	}
	switch call.Do {
	case history.Read:
		if reply == nil {
			return c, true
		}
		seen := cell{known: true, present: reply.OK, value: reply.Value}
		return seen, !c.known || c == seen
	case history.Write:
		return cell{known: true, present: true, value: call.Value}, true
	case history.Delete:
		return cell{known: true}, reply == nil || !c.known || reply.OK == c.present
	default:
		return nil, false
	}
}

// Key implements lincheck.State.
func (c cell) Key() string {
	switch {
	case !c.known:
		return "?"
	case !c.present:
		return "-"
	default:
		return "+" + c.value
	}
}

// String implements lincheck.State.
func (c cell) String() string {
	switch {
	case !c.known:
		return "anything"
	case !c.present:
		return "nothing"
	default:
		return strconv.Quote(c.value)
	}
}
