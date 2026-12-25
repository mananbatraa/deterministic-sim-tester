package dcache

import (
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/targets/dcache/report"
)

const ms = time.Millisecond

// two shards: x leads a with the replica y, and z is alone in b.
var small = []report.Member{{Name: "x", Shard: "a", Primary: true}, {Name: "y", Shard: "a"}, {Name: "z", Shard: "b", Primary: true}}

func rep(role string, keys ...string) *report.Report {
	r := &report.Report{Role: role, Alive: []string{"x", "y", "z"}, Primaries: map[string]string{"a": "x", "b": "z"}}
	for _, k := range keys {
		r.Items = append(r.Items, report.Item{Key: k, Value: "v"})
	}
	return r
}

func observe(t *testing.T, r *rules, name string, now time.Duration, report *report.Report) {
	t.Helper()
	if err := r.observe(name, now, report); err != nil {
		t.Fatal(err)
	}
}

func wantError(t *testing.T, err error, text string) {
	t.Helper()
	if text == "" && err != nil || text != "" && (err == nil || !strings.Contains(err.Error(), text)) {
		t.Errorf("error = %v, want %q", err, text)
	}
}

func TestLastCopy(t *testing.T) {
	const k = "once.1"
	for _, tt := range []struct {
		name string
		do   func(r *rules)
		want string
	}{
		{"both throw it away", func(r *rules) {
			observe(t, r, "y", 200*ms, rep("replica"))
			observe(t, r, "x", 210*ms, rep("primary"))
			observe(t, r, "y", 300*ms, rep("replica"))
			observe(t, r, "z", 300*ms, rep("primary"))
		}, "x had the last copy of once.1"},
		{"nobody else has answered yet", func(r *rules) {
			observe(t, r, "y", 200*ms, rep("replica"))
			observe(t, r, "x", 210*ms, rep("primary"))
			observe(t, r, "y", 300*ms, rep("replica"))
		}, ""},
		{"the other one still has it", func(r *rules) {
			for i := range 5 {
				observe(t, r, "y", time.Duration(200+100*i)*ms, rep("replica"))
				observe(t, r, "x", time.Duration(210+100*i)*ms, rep("primary", k))
				observe(t, r, "z", time.Duration(220+100*i)*ms, rep("primary"))
			}
		}, ""},
		{"it has moved to the other shard", func(r *rules) {
			observe(t, r, "y", 200*ms, rep("replica"))
			observe(t, r, "x", 210*ms, rep("primary"))
			observe(t, r, "z", 220*ms, rep("primary", k))
			observe(t, r, "y", 300*ms, rep("replica"))
		}, ""},
		{"the one that got it has crashed", func(r *rules) {
			observe(t, r, "y", 200*ms, rep("replica"))
			observe(t, r, "x", 210*ms, rep("primary"))
			r.down("z", 215*ms)
			observe(t, r, "y", 300*ms, rep("replica"))
			observe(t, r, "z", 300*ms, rep("primary"))
			observe(t, r, "z", 400*ms, rep("primary"))
		}, ""},
		{"a crash took one, and the other one is thrown away", func(r *rules) {
			r.down("x", 150*ms)
			observe(t, r, "x", 200*ms, rep("primary"))
			observe(t, r, "y", 210*ms, rep("replica"))
			observe(t, r, "x", 300*ms, rep("primary"))
			observe(t, r, "z", 300*ms, rep("primary"))
		}, "y had the last copy"},
		{"the one that got it has shut down and kept it for itself", func(r *rules) {
			observe(t, r, "y", 200*ms, rep("replica"))
			observe(t, r, "x", 210*ms, rep("primary"))
			r.left("z")
			observe(t, r, "y", 300*ms, rep("replica"))
			observe(t, r, "x", 310*ms, rep("primary"))
		}, "x had the last copy of once.1"},
		{"both have crashed", func(r *rules) {
			r.down("x", 150*ms)
			r.down("y", 160*ms)
			for i := range 3 {
				observe(t, r, "x", time.Duration(200+100*i)*ms, rep("primary"))
				observe(t, r, "y", time.Duration(210+100*i)*ms, rep("replica"))
				observe(t, r, "z", time.Duration(220+100*i)*ms, rep("primary"))
			}
		}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRules(small)
			observe(t, r, "x", 100*ms, rep("primary", k))
			observe(t, r, "y", 110*ms, rep("replica", k))
			observe(t, r, "z", 120*ms, rep("primary"))
			tt.do(r)
			wantError(t, r.lost, tt.want)
		})
	}
}

// Keys that were never everywhere may vanish with a primary, and those of other kinds are deleted or expire.
func TestOnlyCompleteKeysCanBeLost(t *testing.T) {
	r := newRules(small)
	observe(t, r, "x", 100*ms, rep("primary", "brief.1", "hot.1", "once.1"))
	observe(t, r, "y", 110*ms, rep("replica", "brief.1", "hot.1"))
	observe(t, r, "z", 120*ms, rep("primary"))
	for i := range 3 {
		observe(t, r, "x", time.Duration(200+100*i)*ms, rep("primary"))
		observe(t, r, "y", time.Duration(210+100*i)*ms, rep("replica"))
		observe(t, r, "z", time.Duration(220+100*i)*ms, rep("primary"))
	}
	wantError(t, r.lost, "")
}

func TestBadReports(t *testing.T) {
	r := newRules(small)
	wantError(t, r.observe("w", 0, rep("primary")), "not in the layout")
	wantError(t, r.observe("x", 0, rep("primary", "b", "a")), "not sorted")
	wantError(t, r.take("x", 0, []byte(`{"Role":"primary","New":1}`)), "New")
	wantError(t, r.take("x", 0, []byte(`{`)), "dcache: report")
	wantError(t, r.take("x", 0, []byte(`{"Role":"primary","Items":[{"Key":"a","Value":"1"}]}`)), "")
}

func TestAgreedAndReplicated(t *testing.T) {
	const wall = 1000
	for _, tt := range []struct {
		name      string
		change    func(x, y, z *report.Report)
		cluster   string // error of agreed
		different string // error of replicated, if agreed has none
	}{
		{"all is well", func(_, _, _ *report.Report) {}, "", ""},
		{"a node is missed", func(_, _, z *report.Report) { z.Alive = z.Alive[:2] }, "z sees only [x y]", ""},
		{"two views", func(_, y, _ *report.Report) { y.Primaries["a"] = "y" }, "see other primaries", ""},
		{"no primary", func(x, y, z *report.Report) {
			for _, r := range []*report.Report{x, y, z} {
				delete(r.Primaries, "b")
			}
		}, "shard b has no primary", ""},
		{"two primaries", func(_, y, _ *report.Report) { y.Role = "primary" }, "y is a primary", ""},
		{"nobody feels responsible", func(x, _, _ *report.Report) { x.Role = "replica" }, "x is a replica", ""},
		{"the replica lacks a key", func(_, y, _ *report.Report) { y.Items = nil }, "", "y does not have what its primary x has"},
		{"the replica has more", func(_, y, _ *report.Report) { y.Items = append(y.Items, report.Item{Key: "z"}) }, "", "y has what its primary x does not have"},
		{"another value", func(_, y, _ *report.Report) { y.Items[0].Value = "w" }, "", "y does not have"},
		{"what has expired does not count", func(_, y, _ *report.Report) {
			y.Items = append(y.Items, report.Item{Key: "z", Expires: wall})
		}, "", ""},
		{"what will expire does", func(_, y, _ *report.Report) {
			y.Items = append(y.Items, report.Item{Key: "z", Expires: wall + 1})
		}, "", "y has what"},
		{"a key in the wrong shard", func(_, _, z *report.Report) { z.Foreign = []string{"q"} }, "", "keys of another shard: [q]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRules(small)
			x, y, z := rep("primary", "k"), rep("replica", "k"), rep("primary")
			tt.change(x, y, z)
			for name, rep := range map[string]*report.Report{"x": x, "y": y, "z": z} {
				observe(t, r, name, 0, rep)
			}
			wantError(t, r.agreed(), tt.cluster)
			wantError(t, r.replicated(wall), tt.cluster+tt.different)
			r.down("y", 0)
			wantError(t, r.agreed(), "is not running")
		})
	}
}

// op returns an answered operation that runs from one time to another. Its position in the order of events is its time in milliseconds.
func op(do history.Action, key, value string, from, to time.Duration) history.Op {
	o := history.Op{
		Call:   history.Call{Do: do, Key: key},
		Invoke: history.Moment{At: from, Pos: 1 + int(from/ms)}, Return: history.Moment{At: to, Pos: 1 + int(to/ms)}, Outcome: history.OK,
	}
	if do == history.Write {
		o.Call.Value = value
	} else {
		o.Reply = history.Reply{Value: value, OK: value != ""}
	}
	return o
}

func TestOverwritten(t *testing.T) {
	const s = time.Second
	old := op(history.Write, "hot.1", "a", 20*s, 20*s+ms)
	newer := op(history.Write, "hot.1", "b", 21*s, 21*s+ms)
	stale := op(history.Read, "hot.1", "a", 23*s, 23*s+ms)
	unknown := newer
	unknown.Outcome = history.Info
	repeated := old
	repeated.Return.At += 399 * ms
	for _, tt := range []struct {
		name string
		h    history.History
		do   func(r *rules)
		want string
	}{
		{"an old value comes back", history.History{old, newer, stale}, nil, "returned an old value"},
		{"also if recorded during trouble", history.History{old, newer, op(history.Read, "?hot.1", "a", 23*s, 24*s)}, nil, "returned an old value"},
		{"the new value is right", history.History{old, newer, op(history.Read, "hot.1", "b", 23*s, 24*s)}, nil, ""},
		{"nothing is no old value", history.History{old, newer, op(history.Read, "hot.1", "", 23*s, 24*s)}, nil, ""},
		{"another key", history.History{old, newer, op(history.Read, "hot.2", "a", 23*s, 24*s)}, nil, ""},
		{"the read began before", history.History{old, newer, op(history.Read, "hot.1", "a", 21*s, 24*s)}, nil, ""},
		{"the writes overlap", history.History{old, op(history.Write, "hot.1", "b", 20*s, 21*s), stale}, nil, ""},
		{"the newer write is unknown", history.History{old, unknown, stale}, nil, ""},
		{"the old write may have been repeated", history.History{repeated, newer, stale}, nil, ""},
		{"a crash right after", history.History{old, newer, stale}, func(r *rules) { r.down("x", 21*s+500*ms) }, ""},
		{"a crash later", history.History{old, newer, stale}, func(r *rules) { r.down("x", 22*s+500*ms) }, "returned an old value"},
		{"trouble not long before", history.History{old, newer, stale}, func(r *rules) { r.trouble(10*s, 0) }, ""},
		{"trouble long before", history.History{old, newer, stale}, func(r *rules) { r.trouble(8*s, 0) }, "returned an old value"},
		{"trouble at the read", history.History{old, newer, stale}, func(r *rules) { r.trouble(23*s, 0) }, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRules(small)
			if tt.do != nil {
				tt.do(r)
			}
			wantError(t, r.overwritten(tt.h), tt.want)
		})
	}
}

func TestExpired(t *testing.T) {
	w := op(history.Write, "brief.1", "a", 0, 10*ms)
	limit := w.Return.At + report.TTL + slack
	wantError(t, newRules(small).expired(history.History{w, op(history.Read, "brief.1", "a", limit, limit+ms)}), "")
	wantError(t, newRules(small).expired(history.History{w, op(history.Read, "?brief.1", "a", limit+1, limit+ms)}), "had expired")
	wantError(t, newRules(small).expired(history.History{w, op(history.Read, "brief.1", "", limit+1, limit+ms)}), "")
	hot := op(history.Write, "hot.1", "a", 0, 10*ms)
	wantError(t, newRules(small).expired(history.History{hot, op(history.Read, "hot.1", "a", limit+1, limit+ms)}), "")
}

func TestInvented(t *testing.T) {
	w := op(history.Write, "?hot.1", "a", 0, ms)
	w.Outcome = history.Info // may still have happened
	wantError(t, invented(history.History{w, op(history.Read, "hot.1", "a", 2*ms, 3*ms)}), "")
	wantError(t, invented(history.History{w, op(history.Read, "hot.1", "", 2*ms, 3*ms)}), "")
	wantError(t, invented(history.History{w, op(history.Read, "hot.1", "b", 2*ms, 3*ms)}), "nobody has written")
	wantError(t, invented(history.History{w, op(history.Read, "hot.2", "a", 2*ms, 3*ms)}), "nobody has written")
}

func TestTroubleIsJoined(t *testing.T) {
	r := newRules(small)
	for _, at := range []time.Duration{100, 110, 200} {
		r.trouble(at*ms, 10*ms)
	}
	if len(r.troubles) != 2 || r.troubles[0] != (span{100 * ms, 110 * ms}) {
		t.Errorf("troubles = %v", r.troubles)
	}
	for _, tt := range []struct {
		from, to time.Duration
		calm     bool
	}{{0, 99, true}, {0, 100, false}, {103, 104, false}, {111, 199, true}, {150, 300, false}} {
		if got := r.calm(tt.from*ms, tt.to*ms); got != tt.calm {
			t.Errorf("calm(%d, %d) = %v", tt.from, tt.to, got)
		}
	}
}

func TestFailoversAreCounted(t *testing.T) {
	r := newRules(small)
	for _, role := range []string{"replica", "primary", "primary", "replica", "primary"} {
		observe(t, r, "y", 0, rep(role))
	}
	r.down("y", 0)
	observe(t, r, "y", 0, rep("primary")) // has started as one
	if r.failovers != 2 {
		t.Errorf("%d failovers, want 2", r.failovers)
	}
}

// Nothing but shutdowns since a write: then the key must be somewhere.
func TestVanished(t *testing.T) {
	const s = time.Second
	w := op(history.Write, "once.1", "a", 20*s, 20*s+ms)
	unknown := w
	unknown.Outcome = history.Info
	for _, tt := range []struct {
		name string
		h    history.History
		do   func(r *rules)
		want string
	}{
		{"nobody has it", history.History{w}, nil, "no node has it any more"},
		{"also if recorded during trouble", history.History{op(history.Write, "?once.1", "a", 20*s, 21*s)}, nil, "no node has it any more"},
		{"after shutdowns", history.History{w}, func(r *rules) { r.left("x"); r.left("y") }, "no node has it any more"},
		{"with slow links", history.History{w}, func(r *rules) { r.trouble(20*s, 0) }, "no node has it any more"},
		{"a node has it", history.History{w}, func(r *rules) { observe(t, r, "z", 22*s, rep("primary", "once.1")) }, ""},
		{"nobody knows whether it was written", history.History{unknown}, nil, ""},
		{"a key that others delete", history.History{op(history.Write, "hot.1", "a", 20*s, 21*s)}, nil, ""},
		{"a key that expires", history.History{op(history.Write, "brief.1", "a", 20*s, 21*s)}, nil, ""},
		{"it was only read", history.History{op(history.Read, "once.1", "a", 20*s, 21*s)}, nil, ""},
		{"a crash since", history.History{w}, func(r *rules) { r.down("x", 30*s) }, ""},
		{"a crash before", history.History{w}, func(r *rules) { r.down("x", 19*s) }, "no node has it any more"},
		{"a partition since", history.History{w}, func(r *rules) { r.cut(30*s, 0) }, ""},
		{"a partition not long before", history.History{w}, func(r *rules) { r.cut(9*s, 0) }, ""},
		{"a partition long before", history.History{w}, func(r *rules) { r.cut(7*s, 0) }, "no node has it any more"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRules(small)
			if tt.do != nil {
				tt.do(r)
			}
			wantError(t, r.vanished(tt.h), tt.want)
		})
	}
}

func TestHarmless(t *testing.T) {
	links := []net.Link{{From: 0, To: 1}}
	for _, tt := range []struct {
		name  string
		fault net.Fault
		want  bool
	}{
		{"a little slow", net.Fault{Name: "slow", Links: links, Delay: 150 * ms, Jitter: 50 * ms}, true},
		{"everywhere", net.Fault{Everywhere: true, Delay: 200 * ms}, true},
		{"too slow", net.Fault{Links: links, Delay: 150 * ms, Jitter: 51 * ms}, false},
		{"cut", net.Cut("cut", links), false},
		{"slow and lossy", net.Fault{Links: links, Delay: ms, Loss: 0.1}, false},
	} {
		if got := harmless(&tt.fault); got != tt.want {
			t.Errorf("%s: harmless = %v", tt.name, got)
		}
	}
}

func TestShutdownsAreCounted(t *testing.T) {
	r := newRules(small)
	observe(t, r, "x", 0, rep("primary"))
	r.left("x")
	if r.shutdowns != 1 || r.latest["x"] != nil || len(r.crashes) != 0 {
		t.Errorf("%d shutdowns, %d crashes, last report %v", r.shutdowns, len(r.crashes), r.latest["x"])
	}
}
