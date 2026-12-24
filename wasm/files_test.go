package wasm_test

import (
	"context"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/guests"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/wasm"
)

// withDisk returns the configuration of a run in which programs have files in /data.
func withDisk(t *testing.T, cfg disk.Config) sim.Config {
	t.Helper()
	disks, err := disk.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return sim.Config{Seed: 1, Disk: disks}
}

var dataDir = wasm.Config{Dir: "/data"}

// The simulated files do what those of the machine do that runs the test.
func TestFilesAreLikeRealOnes(t *testing.T) {
	if testing.Short() {
		t.Skip("builds programs")
	}
	const steps = "400"
	native := filepath.Join(t.TempDir(), "files")
	if out, err := exec.Command("go", "build", "-o", native, "./testdata/files").CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	code, err := guests.Build(context.Background(), "./testdata/files")
	if err != nil {
		t.Fatal(err)
	}
	m, err := guests.Compile(code)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	seen := map[string]int{}
	for seed := range 60 {
		out, err := exec.Command(native, t.TempDir(), strconv.Itoa(seed), steps).Output()
		if err != nil {
			t.Fatal(err)
		}
		want := strings.Split(strings.TrimSpace(string(out)), "\n")
		w := start(t, withDisk(t, disk.Config{}), wasm.Config{Module: m, Dir: "/data"}, "/data", strconv.Itoa(seed), steps)
		if res := w.Run(); res.Failure != nil {
			t.Fatalf("seed %d: %v", seed, res.Failure)
		}
		got := w.output()
		for i := range want {
			if i >= len(got) || got[i] != want[i] {
				t.Fatalf("seed %d: simulated %q\nreal %q", seed, got[min(i, len(got)-1)], want[i])
			}
			f := strings.Fields(want[i])
			seen[f[1]+" "+f[len(f)-1]]++
		}
	}
	for op := range 20 {
		if seen[strconv.Itoa(op)+" ok"] == 0 {
			t.Errorf("operation %d never succeeds: %v", op, seen)
		}
	}
}

func TestPathsAndDirectories(t *testing.T) {
	w := start(t, withDisk(t, disk.Config{}), wasm.Config{Dir: "/var/data"}, "paths", "/var/data")
	mustEnd(t, w, 0)
	wantLines(t, w.output(),
		"mkdir <nil>", "/ [d var/]", "/var [d data/]", "/var/data []",
		"temp true", "write <nil>", "read hello <nil>", "relative hello <nil>",
		"many 300 true",
		"data2: file does not exist", "sub: file does not exist",
		"dir as file: is a directory", "file as dir: not a directory",
		"remove dir: true", "rename dir: true", "rename onto dir: true",
		"stat / true", "stat /var true", "sync parent <nil>", "too many: too many open files after 1024", "again <nil>",
	)
}

// Files that stay are listed even if others are removed in the meantime.
func TestListingADirectoryThatChanges(t *testing.T) {
	w := start(t, withDisk(t, disk.Config{}), dataDir, "list-while-removing")
	mustEnd(t, w, 0)
	wantLines(t, w.output(), "done")
}

func TestChangesOutsideOfTheDirectoryEndTheRun(t *testing.T) {
	for _, tt := range []struct{ op, want string }{
		{"create", "create /x, but only files directly in /data are simulated"},
		{"create-below", "create /data/sub/x, but only files directly"},
		{"mkdir", "make the directory /data/sub, but only files directly"},
		{"rename-out", "rename a file to /x, but only files directly"},
	} {
		w := start(t, withDisk(t, disk.Config{}), dataDir, tt.op)
		f := w.Run().Failure
		if f == nil || f.Kind != sim.FailMisuse || !strings.Contains(f.Msg, tt.want) {
			t.Errorf("%s: %v", tt.op, f)
		}
	}
	w := start(t, sim.Config{}, dataDir, "write-file")
	if f := w.Run().Failure; f == nil || f.Kind != sim.FailMisuse || !strings.Contains(f.Msg, "Config.Disk") {
		t.Errorf("without a disk: %v", f)
	}
}

// A sync takes time, during which the program does nothing else, and its result arrives.
func TestSyncWaitsForTheDisk(t *testing.T) {
	cfg := withDisk(t, disk.Config{SyncLatency: disk.Latency{Base: 30 * time.Millisecond}})
	w := start(t, cfg, dataDir, "sync")
	mustEnd(t, w, 60*time.Millisecond)
	wantLines(t, w.output(), "synced after 30ms <nil>", "tick at 30ms", "directory after 60ms <nil>")
	if !slices.Contains(w.bursts(), "waits for the disk") {
		t.Errorf("%q", w.bursts())
	}
}

func TestDiskFaultsReachTheProgram(t *testing.T) {
	for _, tt := range []struct {
		name  string
		fault disk.Fault
		want  string
	}{
		{"full", disk.Fault{Full: true}, "write: No space left on device"},
		{"write error", disk.Fault{WriteError: 1}, "open: I/O error"},
		{"sync error", disk.Fault{SyncError: 1}, "sync: I/O error"},
		{"read error", disk.Fault{ReadError: 1}, "read: I/O error"},
	} {
		w := start(t, withDisk(t, disk.Config{}), dataDir, "write-file")
		disks, _ := disk.Of(w.Sim)
		tt.fault.Name, tt.fault.Everywhere = tt.name, true
		if _, err := disks.Inject(tt.fault); err != nil {
			t.Fatal(err)
		}
		w.Run()
		if got := w.output(); len(got) != 1 || got[0] != tt.want {
			t.Errorf("%s: %q, want %q", tt.name, got, tt.want)
		}
	}
}

// What was synced survives a power failure, and what was not is lost.
func TestCrashLosesWhatWasNotSynced(t *testing.T) {
	w := start(t, withDisk(t, disk.Config{Crash: disk.CrashLoseAll}), dataDir, "durable")
	w.At(time.Second, "crash", func() { w.Crash(w.id) })
	w.At(2*time.Second, "restart", func() { w.Restart(w.id) })
	w.At(3*time.Second, "kill", func() { w.Kill(w.id) }) // keeps the page cache
	w.At(4*time.Second, "restart", func() { w.Restart(w.id) })
	w.At(5*time.Second, "stop", w.Stop)
	if res := w.Run(); res.Failure != nil {
		t.Fatal(res.Failure)
	}
	wantLines(t, w.output(), `found ""`, `found "synced."`, `found "synced.synced.not synced."`)
}

// The node crashes while the program waits for the disk.
func TestCrashDuringASync(t *testing.T) {
	cfg := withDisk(t, disk.Config{SyncLatency: disk.Latency{Base: time.Second}})
	w := start(t, cfg, dataDir, "sync")
	w.At(500*time.Millisecond, "crash", func() { w.Crash(w.id) })
	if res := w.Run(); res.Failure != nil || res.Reason != sim.StopIdle || len(w.output()) != 0 {
		t.Errorf("%v, %v, %q", res.Failure, res.Reason, w.output())
	}
}
