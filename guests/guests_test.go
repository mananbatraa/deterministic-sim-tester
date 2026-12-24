package guests

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadRefusesStrangeNames(t *testing.T) {
	for _, name := range []string{"", "..", "../wasm", "a/b", "/etc", `a\b`, "./pool", "pool.wasm"} {
		if _, err := Load(name); err == nil || !strings.Contains(err.Error(), "not the name of a program") {
			t.Errorf("Load(%q) = %v", name, err)
		}
	}
}

func TestLoadReportsABuildError(t *testing.T) {
	if _, err := Load("nothing"); err == nil || !strings.Contains(err.Error(), "guests/nothing") {
		t.Errorf("error = %v", err)
	}
}

// The same source gives the same program, whatever flags the tester was built with. Seeds
// depend on that.
func TestBuildIsReproducible(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program")
	}
	a, err := Build(context.Background(), "./pool")
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOFLAGS", "-race")
	t.Setenv("GOWASM", "satconv")
	t.Setenv("GOARCH", "386")
	b, err := Build(context.Background(), importPath+"pool")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(a, b) {
		t.Error("two builds differ")
	}

	// A folder of built programs replaces the toolchain.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "elsewhere.wasm"), a, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(DirVar, dir)
	t.Setenv("PATH", "")
	m, err := Load("elsewhere")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := Load("elsewhere"); err != nil || again != m {
		t.Errorf("loaded twice: %v", err)
	}
	if _, err := Load("missing"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error = %v", err)
	}
}

func TestBuildNeedsGo(t *testing.T) {
	t.Setenv("PATH", "")
	if _, err := Build(context.Background(), "./pool"); err == nil || !strings.Contains(err.Error(), DirVar) {
		t.Errorf("error = %v, want one that mentions %s", err, DirVar)
	}
}
