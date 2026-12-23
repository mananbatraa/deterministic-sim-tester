package spike

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func buildGuest(t *testing.T) []byte {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a wasm guest; skipped with -short")
	}
	out := filepath.Join(t.TempDir(), "guest.wasm")
	cmd := exec.Command("go", "build", "-o", out, "./guest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build guest: %v\n%s", err, b)
	}
	wasm, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return wasm
}

func TestGuestIsDeterministicAndTimeCompressed(t *testing.T) {
	wasm := buildGuest(t)
	ctx := context.Background()

	a, err := Run(ctx, wasm, 1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := Run(ctx, wasm, 1)
	if err != nil {
		t.Fatal(err)
	}
	if a.Stdout != b.Stdout || a.Virtual != b.Virtual {
		t.Fatalf("same seed, different runs:\n%q (%v)\n%q (%v)", a.Stdout, a.Virtual, b.Stdout, b.Virtual)
	}
	c, err := Run(ctx, wasm, 2)
	if err != nil {
		t.Fatal(err)
	}
	if c.Stdout == a.Stdout {
		t.Fatalf("seeds 1 and 2 produced the same output %q", a.Stdout)
	}
	// The guest waits on a 10 s timer after up to 1 s of random sleeps.
	if a.Virtual < 10*time.Second || a.Virtual > 12*time.Second {
		t.Fatalf("virtual time %v, want about 10-11 s", a.Virtual)
	}
	// A guest that really slept would need all of its virtual time. How much
	// less it needs depends on the machine and on what else runs there: the race
	// detector and a loaded CI runner have cost more than 2 s for one run.
	fastest := min(a.Wall, b.Wall, c.Wall)
	if fastest > a.Virtual/2 {
		t.Fatalf("no time compression: %v of wall time at best for %v virtual", fastest, a.Virtual)
	}
	t.Logf("seed 1: %s virtual %v in %v wall", a.Stdout, a.Virtual, fastest)
}
