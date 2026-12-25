// Package findings_test repeats the runs in docs/findings. It is a package of its own because it builds the
// programs with a version of Go that the other tests may not have.
package findings_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/guests"
	"github.com/mananbatraa/deterministic-sim-tester/internal/slow"
	"github.com/mananbatraa/deterministic-sim-tester/target"
	"github.com/mananbatraa/deterministic-sim-tester/targets"
)

// toolchain is the version of Go that the runs were found with. A run belongs to the binaries of its programs, and the
// smallest ones are so small that nothing goes wrong any more if another compiler moves everything a little.
const toolchain = "go1.27.5"

// Every run in docs/findings still fails as it did when it was written down.
func TestFindingsReplay(t *testing.T) {
	if testing.Short() || slow.Guests {
		t.Skip("runs real programs; another step of CI does it without the race detector")
	}
	t.Setenv("GOTOOLCHAIN", toolchain) // the go command downloads it if necessary
	t.Setenv(guests.DirVar, "")        // programs that were built before may come from another one
	const folder = "../../docs/findings"
	files, err := filepath.Glob(filepath.Join(folder, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatalf("no files in %s", folder)
	}
	text, err := os.ReadFile(folder + ".md")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		name := filepath.Base(file)
		t.Run(name, func(t *testing.T) {
			if !strings.Contains(string(text), "(findings/"+name+")") {
				t.Errorf("%s.md does not mention it", folder)
			}
			f, err := os.Open(file)
			if err != nil {
				t.Fatal(err)
			}
			repro, err := target.ReadRepro(f)
			_ = f.Close()
			if err != nil {
				t.Fatal(err)
			}
			tgt, err := targets.Find(repro.Target)
			if err != nil {
				t.Fatal(err)
			}
			rep, err := target.Execute(tgt, repro.Spec, target.Options{})
			if err != nil {
				t.Fatal(err)
			}
			switch repro.Compare(&rep) {
			case target.MatchNone:
				t.Errorf("%s: %v, want %s by %s", rep.Outcome, rep.Failure, repro.Expect.Outcome, repro.Expect.Oracle)
			case target.MatchOutcome:
				t.Log("the same failure, but another execution: something has changed the programs or the engine")
			case target.MatchExact:
			}
		})
	}
}
