package dcache

import (
	"errors"
	"fmt"
	"maps"
	"math"
	"reflect"
	"slices"
	"strconv"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/targets/dcache/report"
)

// span is a time with trouble.
type span struct{ from, to time.Duration }

// missing is a key that a node has given up.
type missing struct {
	by, shard string
	at        time.Duration
	// asked are the nodes that were running then and have not reported since. One of them may have got the key a
	// moment before.
	asked map[string]bool
}

// rules compares what the nodes report about themselves with what distributed-cache promises.
type rules struct {
	layout []report.Member
	// latest has the last report of every node since it has started. A node that is down has none.
	latest map[string]*report.Report
	// complete has the keys that all nodes of a shard had at the same time.
	complete map[string]map[string]bool // by shard
	// missing are the keys of that kind of which nobody has shown a copy since a node has given up its own.
	missing map[string]missing
	// lost is the first violation of the rule that the last copy of a key is not thrown away.
	lost error

	crashes  []time.Duration
	troubles []span // of the network, and paused nodes
	cuts     []span // the same without links that are only a little slow: see harmless

	failovers int
	shutdowns int // that were completed
}

func newRules(layout []report.Member) *rules {
	r := &rules{layout: layout, latest: map[string]*report.Report{}, complete: map[string]map[string]bool{}, missing: map[string]missing{}}
	for _, m := range layout {
		r.complete[m.Shard] = map[string]bool{}
	}
	return r
}

// down notes that a node has crashed. What it had in memory is gone.
func (r *rules) down(name string, now time.Duration) {
	r.crashes = append(r.crashes, now)
	delete(r.latest, name)
	// It may have had one of the missing keys, and then the crash is the reason.
	maps.DeleteFunc(r.missing, func(_ string, m missing) bool { return m.asked[name] })
}

// left notes that a node has ended as it should: after it has handed over what it had. It may have been the last one with
// one of the missing keys, but that is no excuse.
func (r *rules) left(name string) {
	r.shutdowns++
	delete(r.latest, name)
	for _, m := range r.missing { //dst:allow the order does not matter
		delete(m.asked, name)
	}
}

// trouble notes that something other than a crash is going wrong. step is the longest time between two calls
// that still belong together.
func (r *rules) trouble(now, step time.Duration) { r.troubles = extend(r.troubles, now, step) }

// cut notes that the nodes may not be able to talk to each other at all. It is trouble, too.
func (r *rules) cut(now, step time.Duration) { r.cuts = extend(r.cuts, now, step) }

func extend(spans []span, now, step time.Duration) []span {
	if n := len(spans); n > 0 && now-spans[n-1].to <= step {
		spans[n-1].to = now
		return spans
	}
	return append(spans, span{now, now})
}

// harmless reports whether a fault only delays packets, and by so little that nobody gives up waiting for an answer: that
// takes a second, and a request to a new address needs four packets.
func harmless(f *net.Fault) bool {
	rest := *f
	rest.Name, rest.Links, rest.Everywhere, rest.Delay, rest.Jitter = "", nil, false, 0, 0
	return reflect.ValueOf(rest).IsZero() && f.Delay+f.Jitter <= 200*time.Millisecond
}

func (r *rules) shardOf(name string) string {
	for _, m := range r.layout {
		if m.Name == name {
			return m.Shard
		}
	}
	return ""
}

func (r *rules) shards() []string {
	return slices.Sorted(maps.Keys(r.complete)) //dst:allow sorted
}

func has(items []report.Item, key string) bool {
	_, ok := slices.BinarySearchFunc(items, key, func(it report.Item, key string) int {
		switch {
		case it.Key < key:
			return -1
		case it.Key > key:
			return 1
		}
		return 0
	})
	return ok
}

// observe takes a report.
func (r *rules) observe(name string, now time.Duration, rep *report.Report) error {
	shard := r.shardOf(name)
	if shard == "" {
		return fmt.Errorf("dcache: a report of %q, which is not in the layout", name)
	}
	if !slices.IsSortedFunc(rep.Items, func(a, b report.Item) int {
		if a.Key < b.Key {
			return -1
		}
		return 1
	}) {
		return errors.New("dcache: the items of a report are not sorted")
	}
	before := r.latest[name]
	r.latest[name] = rep
	if before != nil {
		if before.Role != rep.Role && rep.Role == "primary" {
			r.failovers++
		}
		r.findLost(name, shard, now, before)
	}
	// Has the whole shard some of these keys now?
	for _, it := range rep.Items {
		if report.KindOf(it.Key) != report.Once || r.complete[shard][it.Key] {
			continue
		}
		if !slices.ContainsFunc(r.layout, func(m report.Member) bool {
			return m.Shard == shard && (r.latest[m.Name] == nil || !has(r.latest[m.Name].Items, it.Key))
		}) {
			r.complete[shard][it.Key] = true
		}
	}
	return nil
}

// findLost looks for keys that a node has given up although nobody else has them. Nobody deletes keys of the
// kind Once, they do not expire, and the nodes have no memory limit. A node that gives a key to another one
// deletes its own copy a moment before the other one reports to have it.
func (r *rules) findLost(name, shard string, now time.Duration, before *report.Report) {
	for _, key := range slices.Sorted(maps.Keys(r.missing)) { //dst:allow sorted
		m := r.missing[key]
		delete(m.asked, name)
		if has(r.latest[name].Items, key) {
			delete(r.missing, key)
		} else if len(m.asked) == 0 && r.lost == nil {
			r.lost = fmt.Errorf("%s had the last copy of %s and has thrown it away by %v; it was on all nodes of shard %s before, and nobody has deleted it",
				m.by, key, m.at, m.shard)
		}
	}
	for _, it := range before.Items {
		if !r.complete[shard][it.Key] || has(r.latest[name].Items, it.Key) {
			continue
		}
		asked := map[string]bool{}
		held := false
		for _, m := range r.layout {
			rep := r.latest[m.Name]
			if rep == nil {
				continue
			}
			held = held || has(rep.Items, it.Key)
			if m.Name != name {
				asked[m.Name] = true
			}
		}
		if !held {
			r.missing[it.Key] = missing{by: name, shard: shard, at: now, asked: asked}
		}
	}
}

// agreed says what is missing until all nodes are up and see the same cluster, in which every shard
// has one primary.
func (r *rules) agreed() error {
	first := r.latest[r.layout[0].Name]
	for _, m := range r.layout {
		rep := r.latest[m.Name]
		switch {
		case rep == nil:
			return fmt.Errorf("%s is not running", m.Name)
		case len(rep.Alive) != len(r.layout):
			return fmt.Errorf("%s sees only %v", m.Name, rep.Alive)
		case !maps.Equal(rep.Primaries, first.Primaries):
			return fmt.Errorf("%s and %s see other primaries: %v and %v", r.layout[0].Name, m.Name, first.Primaries, rep.Primaries)
		}
	}
	for _, shard := range r.shards() {
		if first.Primaries[shard] == "" {
			return fmt.Errorf("shard %s has no primary", shard)
		}
	}
	for _, m := range r.layout {
		if leads := first.Primaries[m.Shard] == m.Name; leads != (r.latest[m.Name].Role == "primary") {
			return fmt.Errorf("%s is a %s, but the primary of shard %s is %s", m.Name, r.latest[m.Name].Role, m.Shard, first.Primaries[m.Shard])
		}
	}
	return nil
}

// replicated says where the nodes of a shard differ, and which keys are in the wrong one. wall is the time
// in Unix milliseconds: values that expire by then do not count.
func (r *rules) replicated(wall int64) error {
	if err := r.agreed(); err != nil {
		return err
	}
	lasting := func(name string) []report.Item {
		return slices.DeleteFunc(slices.Clone(r.latest[name].Items), func(it report.Item) bool {
			return it.Expires != 0 && it.Expires <= wall
		})
	}
	for _, m := range r.layout {
		rep := r.latest[m.Name]
		if len(rep.Foreign) > 0 {
			return fmt.Errorf("%s still has keys of another shard: %v", m.Name, rep.Foreign)
		}
		primary := rep.Primaries[m.Shard]
		mine, theirs := lasting(m.Name), lasting(primary)
		if slices.Equal(mine, theirs) {
			continue
		}
		for _, it := range theirs {
			if !slices.Contains(mine, it) {
				return fmt.Errorf("%s does not have what its primary %s has: %+v", m.Name, primary, it)
			}
		}
		for _, it := range mine {
			if !slices.Contains(theirs, it) {
				return fmt.Errorf("%s has what its primary %s does not have: %+v", m.Name, primary, it)
			}
		}
	}
	return nil
}

// calm reports whether nothing but crashes happened in a time.
func (r *rules) calm(from, to time.Duration) bool { return free(r.troubles, from, to) }

// connected reports whether all nodes were running and could talk to each other in a time, or were down.
func (r *rules) connected(from, to time.Duration) bool { return free(r.cuts, from, to) }

func free(spans []span, from, to time.Duration) bool {
	return !slices.ContainsFunc(spans, func(s span) bool { return s.from <= to && s.to >= from })
}

// steady reports whether no node crashed in a time.
func (r *rules) steady(from, to time.Duration) bool {
	return !slices.ContainsFunc(r.crashes, func(at time.Duration) bool { return at >= from && at <= to })
}

const (
	// aftermath is how long trouble has effects: until the last node has noticed it, has noticed that it is over, and has
	// moved keys back.
	aftermath = 12 * time.Second
	// lag is how long a write may take to get to the replicas.
	lag = time.Second
	// slack is by how much a value may outlive its time: the clock of a node is behind by a millisecond, and
	// an answer needs some time to get to the client.
	slack = 50 * time.Millisecond
	// repeated is how long a write must have taken if the client has given up an attempt, which can
	// still be carried out later.
	repeated = 400 * time.Millisecond
	forever  = time.Duration(math.MaxInt64)
)

// overwritten looks for a read that returns a value although a newer one had been confirmed before. distributed-cache
// allows for that in some cases: a primary that crashes may take its last writes along, and after a partition, one
// side loses what it has written. There must be another reason here: no trouble with the network for a long
// time and no crash in the second after the newer write.
func (r *rules) overwritten(h history.History) error {
	writes := map[string][]*history.Op{} // by key
	for i := range h {
		if h[i].Call.Do == history.Write && h[i].Outcome == history.OK {
			key, _ := report.Key(h[i].Call.Key)
			writes[key] = append(writes[key], &h[i])
		}
	}
	for i := range h {
		read := &h[i]
		if read.Call.Do != history.Read || read.Outcome != history.OK || !read.Reply.OK {
			continue
		}
		key, _ := report.Key(read.Call.Key)
		n := slices.IndexFunc(writes[key], func(w *history.Op) bool { return w.Call.Value == read.Reply.Value })
		if n < 0 {
			continue // its write was never confirmed, so it can happen at any time
		}
		old := writes[key][n]
		if old.Return.At-old.Invoke.At >= repeated {
			continue
		}
		for _, w := range writes[key] {
			if !old.Before(w) || !w.Before(read) || !r.calm(w.Invoke.At-aftermath, read.Return.At) {
				continue
			}
			if r.steady(w.Invoke.At, w.Return.At+lag) {
				return fmt.Errorf("%v returned an old value, which %v had replaced", read, w)
			}
		}
	}
	return nil
}

// vanished looks for a key that is gone although its write was confirmed, nobody has deleted it, and nothing has happened
// to the cluster since but shutdowns, in which a node hands over what it has. The nodes have no memory limit.
func (r *rules) vanished(h history.History) error {
	for i := range h {
		w := &h[i]
		key, _ := report.Key(w.Call.Key)
		if w.Call.Do != history.Write || w.Outcome != history.OK || report.KindOf(key) != report.Once {
			continue
		}
		if !r.connected(w.Invoke.At-aftermath, forever) || !r.steady(w.Invoke.At, forever) {
			continue
		}
		if !slices.ContainsFunc(r.layout, func(m report.Member) bool { return r.latest[m.Name] != nil && has(r.latest[m.Name].Items, key) }) {
			return fmt.Errorf("%v was confirmed, but no node has it any more", w)
		}
	}
	return nil
}

// expired looks for a read that returns a value after its time.
func (r *rules) expired(h history.History) error {
	gone := map[string]*history.Op{} // by value
	for i := range h {
		key, _ := report.Key(h[i].Call.Key)
		if h[i].Call.Do == history.Write && h[i].Outcome == history.OK && report.KindOf(key) == report.Brief {
			gone[h[i].Call.Value] = &h[i]
		}
	}
	for i := range h {
		read := &h[i]
		if read.Call.Do != history.Read || read.Outcome != history.OK || !read.Reply.OK {
			continue
		}
		if w := gone[read.Reply.Value]; w != nil && read.Invoke.At > w.Return.At+report.TTL+slack {
			return fmt.Errorf("%v returned a value that had expired: %v gave it %v to live", read, w, report.TTL)
		}
	}
	return nil
}

// invented looks for a read that returns what nobody has written under that key.
func invented(h history.History) error {
	written := map[string]string{} // the key of every value
	for i := range h {
		if key, _ := report.Key(h[i].Call.Key); h[i].Call.Do == history.Write {
			written[h[i].Call.Value] = key
		}
	}
	for i := range h {
		key, _ := report.Key(h[i].Call.Key)
		if h[i].Call.Do != history.Read || h[i].Outcome != history.OK || !h[i].Reply.OK {
			continue
		}
		if at, ok := written[h[i].Reply.Value]; !ok || at != key {
			return fmt.Errorf("%v returned what nobody has written to %s", &h[i], strconv.Quote(key))
		}
	}
	return nil
}
