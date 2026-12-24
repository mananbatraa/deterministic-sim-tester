package target

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/lincheck"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
)

// Outcome is the judgement of a run.
type Outcome string

// Outcomes.
const (
	// Pass: the run was completed and every check was satisfied.
	Pass Outcome = "pass"
	// Fail: an oracle found a violation.
	Fail Outcome = "fail"
	// Unknown: there is no violation, but not everything was checked. It must
	// never be taken for a pass.
	Unknown Outcome = "unknown"
)

// Names of the oracles that are not kinds of sim.Failure.
const (
	// OracleLinearizability judges the history of the clients.
	OracleLinearizability = "linearizability"
	// OracleDeterminism compares two runs of the same Spec.
	OracleDeterminism = "determinism"
)

// Failure is a violation found by any of the oracles.
type Failure struct {
	// Oracle is the stable name of the check that failed: the kind of a
	// sim.Failure, with the name of the check for invariants, or one of the
	// constants of this package. It has no details of the run in it.
	Oracle string
	// At is when the violation showed.
	At time.Duration
	// Node is the node concerned, or -1.
	Node sim.NodeID
	// Msg explains the failure in one line.
	Msg string
	// Detail explains it at length. It may be empty.
	Detail string
	// Err is the underlying error: a *sim.Failure, a *lincheck.Counterexample or
	// a *sim.NondeterminismError.
	Err error
}

// Error implements error.
func (f *Failure) Error() string { return fmt.Sprintf("%s at %v: %s", f.Oracle, f.At, f.Msg) }

// Unwrap returns the underlying error.
func (f *Failure) Unwrap() error { return f.Err }

func simFailure(f *sim.Failure) *Failure {
	out := &Failure{Oracle: string(f.Kind), At: f.At, Node: f.Node, Msg: f.Msg, Detail: f.Stack, Err: f}
	if f.Check != "" {
		out.Oracle += ": " + f.Check
	}
	return out
}

// Options control how a run is carried out and judged, but not what happens in
// it. The zero value is usable.
type Options struct {
	// Trace, if set, receives every event.
	Trace trace.Sink
	// MaxEvents replaces the event budget of the target. A run that exceeds it
	// has an unknown outcome.
	MaxEvents uint64
	// MaxSteps is the budget of the linearizability check for each key. Zero
	// means lincheck.DefaultMaxSteps.
	MaxSteps int
	// CheckDeterminism makes [Execute] run everything twice and fail with
	// OracleDeterminism if the runs differ. Both traces are held in memory.
	CheckDeterminism bool
}

// Report is the result of a run.
type Report struct {
	// Target is the name of the target.
	Target string
	// Spec is what was asked for, except that its Plan is always explicit: it
	// is the plan that was carried out.
	Spec Spec
	// Outcome is the judgement.
	Outcome Outcome
	// Failure is set if the outcome is Fail.
	Failure *Failure
	// Undecided says what could not be checked. It is set if the outcome is
	// Unknown.
	Undecided []string
	// Result is what the engine says about the run.
	Result sim.Result
	// Nodes are the names of the nodes.
	Nodes []string
	// History is what the clients did. It is nil if the target records none.
	History history.History
	// Counters say how much happened.
	Counters []Counter
	// Ops counts the operations that came up, including those that Spec.Load
	// left out. It is zero if the target does not say that it has Limits.
	Ops int
}

// Counter returns the value of a counter, or 0 if there is none of that name.
func (r *Report) Counter(name string) int {
	for _, c := range r.Counters {
		if c.Name == name {
			return c.Value
		}
	}
	return 0
}

// Run is a run that is set up and ready to start.
type Run struct {
	target *Target
	spec   Spec
	o      Options
	sim    *sim.Sim
	inst   Instance
	gate   *Gate
}

// New sets up a run. It ignores Options.CheckDeterminism.
func New(t *Target, spec Spec, o Options) (*Run, error) {
	setup, err := t.setup(spec.Bug)
	if err != nil {
		return nil, err
	}
	if err := spec.Load.Validate(); err != nil {
		return nil, err
	}
	if !t.Limits && !spec.Load.IsZero() {
		return nil, fmt.Errorf("target: the workload of %s cannot be limited", t.Name)
	}
	spec.Load.Skip = slices.Clone(spec.Load.Skip)
	cfg, err := t.Config()
	if err != nil {
		return nil, fmt.Errorf("target: configure %s: %w", t.Name, err)
	}
	cfg.Seed, cfg.Trace = spec.Seed, o.Trace
	if o.MaxEvents > 0 {
		cfg.MaxEvents = o.MaxEvents
	}
	s, err := sim.New(cfg)
	if err != nil {
		return nil, fmt.Errorf("target: %s: %w", t.Name, err)
	}
	gate := &Gate{s: s, load: spec.Load}
	inst, err := setup(s, gate)
	if err != nil {
		return nil, fmt.Errorf("target: set up %s: %w", t.Name, err)
	}

	if spec.Plan == nil {
		p := inst.Faults
		if len(spec.Kinds) > 0 {
			p.Kinds, p.Steady = spec.Kinds, true
		}
		plan, err := fault.Unleash(s, p)
		if err != nil {
			return nil, fmt.Errorf("target: faults for %s: %w", t.Name, err)
		}
		spec.Plan = &plan
	} else {
		plan := spec.Plan.Clone()
		if err := checkPlan(&plan, inst.Faults.End); err != nil {
			return nil, err
		}
		if err := plan.Apply(s); err != nil {
			return nil, fmt.Errorf("target: plan for %s: %w", t.Name, err)
		}
		spec.Plan = &plan
	}
	return &Run{target: t, spec: spec, o: o, sim: s, inst: inst, gate: gate}, nil
}

// Sim returns the simulation, to look at it or to add to it.
func (r *Run) Sim() *sim.Sim { return r.sim }

// Finish runs the simulation to its end and judges it. An error means that the
// run could not be judged because the target itself is wrong, or because the
// engine had to give up (sim.FailAborted).
func (r *Run) Finish() (Report, error) {
	defer r.sim.Close()
	res := r.sim.Run()
	if f := res.Failure; f != nil && f.Kind == sim.FailAborted {
		return Report{}, fmt.Errorf("target: %s, seed %d: %w", r.target.Name, r.spec.Seed, f)
	}
	rep := Report{Target: r.target.Name, Spec: r.spec, Result: res, Ops: r.gate.begun}
	for _, id := range r.sim.Nodes() {
		rep.Nodes = append(rep.Nodes, r.sim.Name(id))
	}
	if r.inst.Counters != nil {
		rep.Counters = r.inst.Counters()
	}
	if r.inst.Recorder != nil {
		rep.History = r.inst.Recorder.History()
	}

	if res.Failure != nil {
		rep.Failure = simFailure(res.Failure)
	} else {
		if res.Reason != sim.StopIdle && res.Reason != sim.StopRequested {
			rep.Undecided = append(rep.Undecided, fmt.Sprintf("the run was cut off at %v (%v)", res.Time, res.Reason))
		}
		if r.inst.Checks != nil {
			for _, name := range r.inst.Checks.Pending() {
				rep.Undecided = append(rep.Undecided, "the run ended before this was decided: "+name)
			}
		}
		// The history of a run that was cut off can still convict.
		if r.inst.Recorder != nil {
			if err := r.checkHistory(&rep); err != nil {
				return Report{}, err
			}
		}
	}

	switch {
	case rep.Failure != nil:
		rep.Outcome, rep.Undecided = Fail, nil
	case len(rep.Undecided) > 0:
		rep.Outcome = Unknown
	default:
		rep.Outcome = Pass
	}
	return rep, nil
}

func (r *Run) checkHistory(rep *Report) error {
	res, err := lincheck.Check(r.inst.Model, rep.History, lincheck.Options{MaxSteps: r.o.MaxSteps})
	if err != nil {
		return fmt.Errorf("target: the history of %s, seed %d: %w", rep.Target, rep.Spec.Seed, err)
	}
	if c := res.Counterexample(); c != nil {
		rep.Failure = &Failure{
			Oracle: OracleLinearizability, At: c.Culprit.Return.At, Node: sim.NodeID(c.Culprit.Client),
			Msg: c.Error(), Detail: c.Explain(), Err: c,
		}
		return nil
	}
	if err := res.Err(); err != nil {
		rep.Undecided = append(rep.Undecided, err.Error())
	}
	return nil
}

// Execute sets up a run and finishes it.
func Execute(t *Target, spec Spec, o Options) (Report, error) {
	if o.CheckDeterminism {
		return executeTwice(t, spec, o)
	}
	r, err := New(t, spec, o)
	if err != nil {
		return Report{}, err
	}
	return r.Finish()
}

func executeTwice(t *Target, spec Spec, o Options) (Report, error) {
	o.CheckDeterminism = false
	var traces [2]trace.Recorder
	var reports [2]Report
	user := o.Trace
	for i := range reports {
		rec := &traces[i]
		o.Trace = rec
		if i == 0 && user != nil {
			o.Trace = trace.SinkFunc(func(e trace.Event) {
				rec.Emit(e)
				user.Emit(e)
			})
		}
		var err error
		if reports[i], err = Execute(t, spec, o); err != nil {
			return Report{}, err
		}
	}
	a, b := &reports[0], &reports[1]
	var err error
	switch {
	case a.Result.Hash != b.Result.Hash:
		err = &sim.NondeterminismError{
			Seed: spec.Seed, A: a.Result.Hash, B: b.Result.Hash,
			Divergence: trace.Compare(traces[0].Events, traces[1].Events),
		}
	// The rest is not part of the hash.
	case !reflect.DeepEqual(a.Spec.Plan, b.Spec.Plan):
		err = errors.New("the executions match, but their fault plans differ")
	case !reflect.DeepEqual(a.History, b.History):
		err = errors.New("the executions match, but the recorded histories differ")
	case a.Outcome != b.Outcome || a.verdict() != b.verdict():
		err = fmt.Errorf("the executions match, but the verdicts differ: %s and %s", a.verdict(), b.verdict())
	default:
		return *a, nil
	}
	a.Outcome, a.Undecided = Fail, nil
	a.Failure = &Failure{Oracle: OracleDeterminism, Node: -1, Msg: "two runs with the same seed differ", Detail: err.Error(), Err: err}
	return *a, nil
}

// verdict describes the outcome without what differs between equal runs, such
// as the addresses in a stack.
func (r *Report) verdict() string {
	if r.Failure != nil {
		return r.Failure.Error()
	}
	return fmt.Sprint(r.Outcome, r.Undecided)
}
