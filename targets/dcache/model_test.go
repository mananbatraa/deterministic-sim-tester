package dcache

import (
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/targets/dcache/report"
)

func TestCacheModel(t *testing.T) {
	read := func(key string) history.Call { return history.Call{Do: history.Read, Key: key} }
	write := func(key, v string) history.Call { return history.Call{Do: history.Write, Key: key, Value: v} }
	del := func(key string) history.Call { return history.Call{Do: history.Delete, Key: key} }
	value := func(v string) *history.Reply { return &history.Reply{Value: v, OK: true} }
	nothing, done := &history.Reply{}, &history.Reply{OK: true}
	type step struct {
		call  history.Call
		reply *history.Reply
	}
	for _, tt := range []struct {
		name  string
		steps []step // all but the last one are possible
		want  bool   // whether the last one is
		key   string // of the state after it, if it is
	}{
		{"the first read may see anything", []step{{read("hot.1"), value("x")}}, true, "+x"},
		{"or nothing", []step{{read("hot.1"), nothing}}, true, "-"},
		{"but then it is known", []step{{read("hot.1"), value("x")}, {read("hot.1"), value("y")}}, false, ""},
		{"nothing stays nothing", []step{{read("hot.1"), nothing}, {read("hot.1"), value("x")}}, false, ""},
		{"a write is seen", []step{{write("hot.1", "a"), nothing}, {read("hot.1"), value("a")}}, true, "+a"},
		{"and not what was before", []step{{read("hot.1"), value("x")}, {write("hot.1", "a"), nothing}, {read("hot.1"), value("x")}}, false, ""},
		{"a write does not vanish", []step{{write("hot.1", "a"), nothing}, {read("hot.1"), nothing}}, false, ""},
		{"the first delete may find something", []step{{del("hot.1"), done}}, true, "-"},
		{"or not", []step{{del("hot.1"), nothing}}, true, "-"},
		{"a delete finds what is there", []step{{write("hot.1", "a"), nothing}, {del("hot.1"), nothing}}, false, ""},
		{"and only once", []step{{del("hot.1"), done}, {del("hot.1"), done}}, false, ""},
		{"deleted is deleted", []step{{write("hot.1", "a"), nothing}, {del("hot.1"), done}, {read("hot.1"), value("a")}}, false, ""},
		{"an unknown delete happens anyway", []step{{write("hot.1", "a"), nothing}, {del("hot.1"), nil}}, true, "-"},
		{"an unknown read says nothing", []step{{read("hot.1"), nil}}, true, "?"},
		{"values may expire", []step{{write("brief.1", "a"), nothing}, {read("brief.1"), nothing}}, true, "?"},
		{"trouble excuses all", []step{{write(report.Unsettled("hot.1"), "a"), nothing}, {read(report.Unsettled("hot.1")), nothing}}, true, "?"},
		{"no such action", []step{{history.Call{Do: history.CAS, Key: "hot.1"}, done}}, false, ""},
	} {
		s := cache().Init()
		for i, st := range tt.steps {
			next, ok := s.Step(st.call, st.reply)
			if last := i == len(tt.steps)-1; !last && !ok || last && ok != tt.want {
				t.Errorf("%s: step %d possible: %v", tt.name, i, ok)
				break
			}
			if ok {
				s = next
			}
		}
		if tt.want && s.Key() != tt.key {
			t.Errorf("%s: state %s, want %s", tt.name, s.Key(), tt.key)
		}
	}
}
