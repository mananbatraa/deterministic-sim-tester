package target

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
)

// reproVersion is the version of the file format.
const reproVersion = 1

// Repro is a run written down to be repeated: everything that determines it,
// and what happened.
type Repro struct {
	// Target is the name of the target.
	Target string
	// Spec selects the run. Its Plan is explicit and its Kinds are empty.
	Spec Spec
	// Expect is what happened.
	Expect Expectation
}

// Expectation is what a [Repro] leads to.
type Expectation struct {
	// Outcome is the judgement.
	Outcome Outcome `json:"outcome"`
	// Oracle and Message describe the failure, if the outcome is Fail.
	Oracle  string `json:"oracle,omitempty"`
	Message string `json:"message,omitempty"`
	// Hash identifies the execution, in the form of trace.Hash.String.
	Hash string `json:"hash"`
}

// Repro returns the run of a report as something that can be stored.
func (r *Report) Repro() Repro {
	spec := r.Spec
	spec.Kinds = nil
	e := Expectation{Outcome: r.Outcome, Hash: r.Result.Hash.String()}
	if r.Failure != nil {
		e.Oracle, e.Message = r.Failure.Oracle, r.Failure.Msg
	}
	return Repro{Target: r.Target, Spec: spec, Expect: e}
}

// Match says how a new run compares with the one that was written down.
type Match uint8

// Matches, from worst to best.
const (
	// MatchNone: the run ends in another way.
	MatchNone Match = iota
	// MatchOutcome: the run ends in the same way, by the same oracle, but the
	// execution is another. The code has changed since.
	MatchOutcome
	// MatchExact: it is the same execution.
	MatchExact
)

// Compare says whether a report shows what the Repro expects.
func (r *Repro) Compare(rep *Report) Match {
	now := rep.Repro().Expect
	switch {
	case now.Outcome != r.Expect.Outcome || now.Oracle != r.Expect.Oracle:
		return MatchNone
	case now.Hash != r.Expect.Hash:
		return MatchOutcome
	default:
		return MatchExact
	}
}

// reproJSON is the file format. The seed is a string, because other languages
// read numbers as floats, which cannot hold it.
type reproJSON struct {
	Version int          `json:"version"`
	Target  string       `json:"target"`
	Bug     string       `json:"bug,omitempty"`
	Seed    uint64       `json:"seed,string"`
	Load    *loadJSON    `json:"load,omitempty"`
	Expect  *Expectation `json:"expect"`
	Plan    *fault.Plan  `json:"plan"`
}

// loadJSON is a Load with a duration that people can read.
type loadJSON struct {
	From string `json:"from,omitempty"`
	Ops  int    `json:"ops,omitempty"`
	Skip []int  `json:"skip,omitempty"`
}

func (l Load) toJSON() *loadJSON {
	if l.IsZero() {
		return nil
	}
	out := &loadJSON{Ops: l.Ops, Skip: l.Skip}
	if l.From != 0 {
		out.From = l.From.String()
	}
	return out
}

func (l *loadJSON) load() (Load, error) {
	if l == nil {
		return Load{}, nil
	}
	out := Load{Ops: l.Ops, Skip: l.Skip}
	if l.From != "" {
		from, err := time.ParseDuration(l.From)
		if err != nil {
			return Load{}, fmt.Errorf("target: load: %w", err)
		}
		out.From = from
	}
	return out, out.Validate()
}

// Write writes the Repro as indented JSON.
func (r *Repro) Write(w io.Writer) error {
	if r.Spec.Plan == nil {
		return errors.New("target: a repro needs an explicit plan")
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	err := enc.Encode(reproJSON{
		Version: reproVersion, Target: r.Target, Bug: r.Spec.Bug, Seed: r.Spec.Seed,
		Load: r.Spec.Load.toJSON(), Expect: &r.Expect, Plan: r.Spec.Plan,
	})
	if err != nil {
		return fmt.Errorf("target: write repro: %w", err)
	}
	return nil
}

// ReadRepro reads what [Repro.Write] has written. Unknown fields are errors.
func ReadRepro(rd io.Reader) (Repro, error) {
	data, err := io.ReadAll(rd)
	if err != nil {
		return Repro{}, fmt.Errorf("target: read repro: %w", err)
	}
	// Look at the version first, so that a newer file is not reported as one
	// with unknown fields.
	var v struct {
		Version int `json:"version"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return Repro{}, fmt.Errorf("target: read repro: %w", err)
	}
	if v.Version != reproVersion {
		return Repro{}, fmt.Errorf("target: read repro: version %d, want %d", v.Version, reproVersion)
	}
	var in reproJSON
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return Repro{}, fmt.Errorf("target: read repro: %w", err)
	}
	switch {
	case in.Target == "":
		return Repro{}, errors.New("target: read repro: it names no target")
	case in.Plan == nil:
		return Repro{}, errors.New("target: read repro: it has no plan")
	case in.Expect == nil:
		return Repro{}, errors.New("target: read repro: it does not say what to expect")
	}
	switch e := in.Expect; e.Outcome {
	case Pass, Fail, Unknown:
		if (e.Outcome == Fail) != (e.Oracle != "") {
			return Repro{}, fmt.Errorf("target: read repro: outcome %q with oracle %q", e.Outcome, e.Oracle)
		}
	default:
		return Repro{}, fmt.Errorf("target: read repro: unknown outcome %q", e.Outcome)
	}
	load, err := in.Load.load()
	if err != nil {
		return Repro{}, fmt.Errorf("target: read repro: %w", err)
	}
	return Repro{Target: in.Target, Spec: Spec{Bug: in.Bug, Seed: in.Seed, Plan: in.Plan, Load: load}, Expect: *in.Expect}, nil
}
