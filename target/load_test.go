package target

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

func TestLoadString(t *testing.T) {
	for _, tt := range []struct {
		load Load
		want string
	}{
		{Load{}, ""},
		{Load{Ops: 1}, "1 operation"},
		{Load{Ops: 7, From: time.Second}, "7 operations from 1s on"},
		{Load{Skip: []int{1, 4}}, "all operations without 1, 4"},
	} {
		if got := tt.load.String(); got != tt.want || tt.load.IsZero() != (tt.want == "") {
			t.Errorf("%+v: %q, want %q", tt.load, got, tt.want)
		}
	}
}

func TestLoadValidate(t *testing.T) {
	for _, tt := range []struct {
		load Load
		want string // part of the error, or empty
	}{
		{Load{}, ""},
		{Load{From: time.Second, Ops: 3, Skip: []int{1, 2, 3}}, ""},
		{Load{Skip: []int{1000}}, ""},
		{Load{From: -1}, "From"},
		{Load{Ops: -1}, "Ops"},
		{Load{Skip: []int{0}}, "operation 0, which does not exist"},
		{Load{Ops: 3, Skip: []int{4}}, "operation 4, which does not exist"},
		{Load{Skip: []int{2, 1}}, "ascending"},
		{Load{Skip: []int{2, 2}}, "ascending"},
	} {
		err := tt.load.Validate()
		if (err == nil) != (tt.want == "") || err != nil && !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%+v: error %v, want %q", tt.load, err, tt.want)
		}
	}
}

func TestGate(t *testing.T) {
	s, err := sim.New(sim.Config{})
	if err != nil {
		t.Fatal(err)
	}
	var none *Gate
	if none.Limited() || none.Wait() != 0 || none.Next() != Go {
		t.Error("without a gate something is left out")
	}
	open := &Gate{s: s}
	for range 5 {
		if open.Next() != Go {
			t.Error("an open gate is closed")
		}
	}
	if open.Limited() || open.Wait() != 0 || open.begun != 5 {
		t.Errorf("open gate: %+v", open)
	}

	g := &Gate{s: s, load: Load{From: 3 * time.Second, Ops: 4, Skip: []int{2, 4}}}
	if !g.Limited() || g.Wait() != 3*time.Second {
		t.Errorf("wait %v", g.Wait())
	}
	s.RunFor(time.Second)
	if g.Wait() != 2*time.Second {
		t.Errorf("wait %v after 1s", g.Wait())
	}
	s.RunFor(time.Minute)
	if g.Wait() != 0 {
		t.Errorf("wait %v when it is too late", g.Wait())
	}
	var turns []Turn
	for range 6 {
		turns = append(turns, g.Next())
	}
	if want := []Turn{Go, Skip, Go, Skip, Stop, Stop}; !reflect.DeepEqual(turns, want) || g.begun != 4 {
		t.Errorf("turns %v, want %v; %d begun", turns, want, g.begun)
	}
}

// ticker is a target that does one thing every 100 ms, and says what.
func ticker(did *[]int) *Target {
	return &Target{
		Name: "ticker", About: "ticks", Limits: true,
		Config: func() (sim.Config, error) { return sim.Config{}, nil },
		Setup: func(s *sim.Sim, gate *Gate) (Instance, error) {
			*did = nil
			for i := range 10 {
				s.At(gate.Wait()+time.Duration(i)*100*time.Millisecond, "tick", func() {
					if gate.Next() == Go {
						*did = append(*did, int(s.Now().Milliseconds()))
					}
				})
			}
			s.At(5*time.Second, "done", s.Stop)
			return Instance{Faults: fault.Profile{End: healed}}, nil
		},
	}
}

func TestLoadOfARun(t *testing.T) {
	var did []int
	tgt := ticker(&did)
	skip := []int{1, 3}
	spec := Spec{Plan: &fault.Plan{}, Load: Load{From: time.Second, Ops: 4, Skip: skip}}
	rep := execute(t, tgt, spec, Options{CheckDeterminism: true})
	if want := []int{1100, 1300}; !reflect.DeepEqual(did, want) || rep.Ops != 4 {
		t.Errorf("did %v of %d, want %v", did, rep.Ops, want)
	}
	skip[0] = 2
	if rep.Spec.Load.Skip[0] != 1 {
		t.Error("the report shares memory with the caller")
	}
	if rep := execute(t, tgt, Spec{Plan: &fault.Plan{}}, Options{}); rep.Ops != 10 || len(did) != 10 {
		t.Errorf("%d operations without limits", rep.Ops)
	}

	repro := rep.Repro()
	var b bytes.Buffer
	if err := repro.Write(&b); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(b.String(), `"from": "1s"`) {
		t.Errorf("file:\n%s", &b)
	}
	back, err := ReadRepro(&b)
	if err != nil || !reflect.DeepEqual(back.Spec.Load, rep.Spec.Load) {
		t.Errorf("read back %+v, %v", back.Spec.Load, err)
	}

	if _, err := Execute(tgt, Spec{Load: Load{Ops: -1}}, Options{}); err == nil || !strings.Contains(err.Error(), "Ops") {
		t.Errorf("error %v", err)
	}
	if _, err := Execute(demo(nil), Spec{Load: Load{Ops: 1}}, Options{}); err == nil || !strings.Contains(err.Error(), "cannot be limited") {
		t.Errorf("error %v", err)
	}
}
