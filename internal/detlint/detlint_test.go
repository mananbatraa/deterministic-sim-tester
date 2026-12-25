package detlint

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// enginePackages are the packages that run inside a native simulation,
// relative to the module root.
var enginePackages = []string{
	"fault", "history", "invariant", "lincheck", "target", "sim", "sim/clock", "sim/disk", "sim/net", "sim/rng", "sim/tcp", "trace", "wasm", "wasm/bridge",
	"internal/canon", "internal/eventq", "internal/model", "internal/wire",
	"targets", "targets/abd", "targets/dcache", "targets/dcache/report", "targets/election", "targets/httpkv", "targets/lease", "targets/pingpong", "targets/pool", "targets/raftkv", "targets/register", "targets/wal",
}

func TestEngineIsClean(t *testing.T) {
	for _, pkg := range enginePackages {
		t.Run(pkg, func(t *testing.T) {
			t.Parallel()
			findings, err := Check(filepath.Join("..", "..", filepath.FromSlash(pkg)))
			if err != nil {
				t.Fatal(err)
			}
			for _, f := range findings {
				t.Error(f)
			}
		})
	}
}

// A new package under sim/ or targets/ must be added to enginePackages.
func TestEveryEnginePackageIsListed(t *testing.T) {
	root := filepath.Join("..", "..")
	listed := map[string]bool{}
	for _, p := range enginePackages {
		listed[p] = true
	}
	for _, top := range []string{"sim", "targets"} {
		err := filepath.WalkDir(filepath.Join(root, top), func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
				return err
			}
			rel, err := filepath.Rel(root, filepath.Dir(p))
			if err != nil {
				return err
			}
			if pkg := filepath.ToSlash(rel); !listed[pkg] {
				listed[pkg] = true // report once
				t.Errorf("package %s is not checked; add it to enginePackages", pkg)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestReportsEveryViolation(t *testing.T) {
	dir := filepath.Join("testdata", "bad")
	src, err := os.ReadFile(filepath.Join(dir, "bad.go"))
	if err != nil {
		t.Fatal(err)
	}
	type want struct {
		line int
		text string
	}
	var wants []want
	quoted := regexp.MustCompile(`"([^"]+)"`)
	for i, line := range strings.Split(string(src), "\n") {
		_, spec, ok := strings.Cut(line, "// want")
		if !ok {
			continue
		}
		at := i + 1
		if strings.HasPrefix(spec, "-above") {
			at--
		}
		for _, m := range quoted.FindAllStringSubmatch(spec, -1) {
			wants = append(wants, want{at, m[1]})
		}
	}
	findings, err := Check(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range wants {
		found := false
		for i, f := range findings {
			if f.Pos.Line == w.line && strings.Contains(f.Msg, w.text) {
				findings = append(findings[:i], findings[i+1:]...)
				found = true
				break
			}
		}
		if !found {
			t.Errorf("line %d: no finding containing %q", w.line, w.text)
		}
	}
	for _, f := range findings {
		t.Errorf("unexpected finding: %v", f)
	}
}

func TestAcceptsCleanCode(t *testing.T) {
	findings, err := Check(filepath.Join("testdata", "good"))
	if err != nil {
		t.Fatal(err)
	}
	if len(findings) != 0 {
		t.Fatalf("findings in clean code: %v", findings)
	}
}

func TestEmptyDirectoryIsAnError(t *testing.T) {
	if _, err := Check(t.TempDir()); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("err = %v, want fs.ErrNotExist", err)
	}
}
