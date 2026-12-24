package bridge_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/fault"
	"github.com/mananbatraa/deterministic-sim-tester/guests"
	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/invariant"
	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
	"github.com/mananbatraa/deterministic-sim-tester/sim/tcp"
	"github.com/mananbatraa/deterministic-sim-tester/trace"
	"github.com/mananbatraa/deterministic-sim-tester/wasm"
	"github.com/mananbatraa/deterministic-sim-tester/wasm/bridge"
)

var peer = sync.OnceValues(func() (*wasm.Module, error) {
	code, err := guests.Build(context.Background(), "./testdata/peer")
	if err != nil {
		return nil, err
	}
	return guests.Compile(code)
})

type world struct {
	*sim.Sim
	t   testing.TB
	rec trace.Recorder
}

func newWorld(t testing.TB, seed uint64, link net.LinkConfig, limit time.Duration) *world {
	t.Helper()
	if testing.Short() {
		t.Skip("builds a program for wasm")
	}
	network, err := net.New(net.Config{Default: link})
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t}
	if w.Sim, err = sim.New(sim.Config{Seed: seed, Network: network, MaxTime: limit, Trace: &w.rec}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(w.Close)
	return w
}

// add adds a node that runs a program of testdata/peer.
func (w *world) add(name, program string, more ...func() wasm.Extension) sim.NodeID {
	w.t.Helper()
	m, err := peer()
	if err != nil {
		w.t.Fatal(err)
	}
	connections, err := bridge.Connections(w.Sim, tcp.Config{})
	if err != nil {
		w.t.Fatal(err)
	}
	f, err := wasm.New(wasm.Config{Module: m, Args: []string{"peer", program}, Extensions: append(more, connections)})
	if err != nil {
		w.t.Fatal(err)
	}
	return w.AddNode(name, f)
}

func (w *world) output(id sim.NodeID) []string {
	var lines []string
	for _, e := range w.rec.Events {
		if e.Kind == trace.KindLog && e.Node == int(id) {
			lines = append(lines, e.Detail)
		}
	}
	return lines
}

func (w *world) exited(id sim.NodeID) bool {
	g, ok := w.Node(id).(*wasm.Guest)
	if !ok {
		return false
	}
	_, done := g.Exited()
	return done
}

func (w *world) run() sim.Result {
	w.t.Helper()
	res := w.Run()
	if res.Failure != nil {
		w.t.Fatalf("%v\n%s", res.Failure, res.Failure.Stack)
	}
	return res
}

// The tests of the Go project for connections, with a node that talks to itself.
func TestConformance(t *testing.T) {
	t.Parallel()
	if testing.Short() {
		t.Skip("builds a program for wasm")
	}
	file := filepath.Join(t.TempDir(), "test.wasm")
	cmd := exec.Command("go", "test", "-c", "-o", file, "../../guest")
	cmd.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	code, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	m, err := guests.Compile(code)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	w := newWorld(t, 1, net.LAN(), time.Hour)
	connections, err := bridge.Connections(w.Sim, tcp.Config{})
	if err != nil {
		t.Fatal(err)
	}
	f, err := wasm.New(wasm.Config{Module: m, Args: []string{"test", "-test.v"}, Extensions: []func() wasm.Extension{connections}})
	if err != nil {
		t.Fatal(err)
	}
	id := w.AddNode("test", f)
	res := w.Run()
	out := strings.Join(w.output(id), "\n")
	if res.Failure != nil || !w.exited(id) || !strings.Contains(out, "PASS: TestConn/") {
		t.Fatalf("%v\n%s", res.Failure, out)
	}
}

func TestErrors(t *testing.T) {
	w := newWorld(t, 1, net.LinkConfig{Latency: net.Latency{Base: time.Millisecond}}, time.Minute)
	w.add("server", "echo")
	w.Crash(w.add("down", "nothing"))
	w.add("silent", "silent")
	id := w.add("client", "errors")
	w.run()
	if !w.exited(id) {
		t.Fatal("the program is not done")
	}
	const none = " | refused=false reset=false timeout=false deadline=false closed=false nohost=false"
	flag := func(name string) string { return strings.Replace(none, name+"=false", name+"=true", 1) }
	late := strings.Replace(flag("timeout"), "deadline=false", "deadline=true", 1)
	want := []string{
		"nobody listens: dial tcp server:8: connect: Connection refused" + flag("refused"),
		"no host: dial tcp: lookup nowhere: no such host" + flag("nohost"),
		"network: dial tcp: unknown network udp" + none,
		"no port: dial tcp: address server: missing port in address" + none,
		"bad port: dial tcp: address server:70000: invalid port" + none,
		"in use: listen tcp client:49153: bind: Address already in use" + none,
		"listen udp: listen tcp: unknown network udp" + none,
		"closed listener: accept tcp client:49153: use of closed network connection" + flag("closed"),
		"close again: close tcp client:49153: use of closed network connection" + flag("closed"),
		"canceled: dial tcp: context canceled" + none,
		"host is down: dial tcp down:7: i/o timeout" + late,
		"after 300ms",
		"server:7 tcp true client",
		"empty read: <nil>" + none,
		"read deadline: read tcp LOCAL->server:7: i/o timeout" + late,
		"half close: <nil>" + none,
		"half close again: close tcp LOCAL->server:7: shutdown: Socket is not connected" + none,
		"write after half close: write tcp LOCAL->server:7: write: Broken pipe" + none,
		"end EOF",
		"close: <nil>" + none,
		"close again: close tcp LOCAL->server:7: use of closed network connection" + flag("closed"),
		"set: set tcp LOCAL->server:7: use of closed network connection" + flag("closed"),
		"write: write tcp LOCAL->server:7: use of closed network connection" + flag("closed"),
		"write deadline: write tcp LOCAL->silent:7: i/o timeout" + late,
		"buffered 99116",
	}
	got := w.output(id)
	for i := range max(len(got), len(want)) {
		var g, e string
		if i < len(got) {
			g = got[i]
		}
		if i < len(want) {
			e = want[i]
		}
		if before, after, ok := strings.Cut(g, "client:4915"); ok && strings.Contains(e, "LOCAL") {
			g = before + "LOCAL" + after[1:]
		}
		if g != e {
			t.Errorf("line %d:\n got %s\nwant %s", i, g, e)
		}
	}
}

// chaos runs two clients against a server under random faults, and all of them must finish
// after the network and the nodes have healed.
func chaos(t *testing.T, seeds uint64, server, program string) {
	for seed := range seeds {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			t.Parallel()
			run := func() (*world, sim.Result) {
				w := newWorld(t, seed, net.Hostile(), 20*time.Minute)
				w.add("server", server)
				clients := []sim.NodeID{w.add("ann", program), w.add("bob", program)}
				plan, err := fault.Unleash(w.Sim, fault.Profile{End: 20 * time.Second, Clients: clients})
				if err != nil {
					t.Fatal(err)
				}
				checks := invariant.New(w.Sim)
				checks.Settles("the clients finish", plan.Heal, 15*time.Minute, func() error {
					for _, id := range clients {
						if !w.exited(id) {
							return invariant.ErrNotYet
						}
					}
					w.Stop()
					return nil
				})
				return w, w.run()
			}
			w, res := run()
			for _, id := range []sim.NodeID{1, 2} {
				if out := w.output(id); len(out) != 1 || !strings.HasPrefix(out[0], "done") {
					t.Errorf("%v: %q", id, out)
				}
			}
			if seed < 4 {
				if _, again := run(); again.Hash != res.Hash {
					t.Error("the same seed gives another run")
				}
			}
		})
	}
}

func TestStreamsUnderFaults(t *testing.T) { chaos(t, 24, "echo", "stream") }

// The HTTP server and client of the standard library.
func TestHTTPUnderFaults(t *testing.T) { chaos(t, 24, "web", "fetch") }

func TestHTTPCancellationReachesTheServer(t *testing.T) {
	w := newWorld(t, 1, net.LAN(), time.Minute)
	server := w.add("server", "web")
	client := w.add("client", "fetch")
	w.run()
	if out := w.output(client); !slices.Equal(out, []string{"done true"}) {
		t.Errorf("client: %q", out)
	}
	if out := w.output(server); !slices.Equal(out, []string{"the client left: context canceled"}) {
		t.Errorf("server: %q", out)
	}
}

// When a program ends, its data is still delivered, and others see that it is gone.
func TestExitClosesConnections(t *testing.T) {
	w := newWorld(t, 1, net.LAN(), time.Minute)
	server := w.add("server", "count")
	w.add("client", "tidy")
	if res := w.run(); res.Reason != sim.StopIdle {
		t.Errorf("ended with %v", res.Reason)
	}
	if out := w.output(server); !slices.Equal(out, []string{"50000 <nil>"}) {
		t.Errorf("%q", out)
	}
}

func TestNoConnectionIsLeftBehind(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a program for wasm")
	}
	m, err := peer()
	if err != nil {
		t.Fatal(err)
	}
	disks, err := disk.New(disk.Config{SyncLatency: disk.Latency{Base: 10 * time.Millisecond}})
	if err != nil {
		t.Fatal(err)
	}
	w := &world{t: t}
	if w.Sim, err = sim.New(sim.Config{Seed: 1, Disk: disks, MaxTime: time.Minute, Trace: &w.rec}); err != nil {
		t.Fatal(err)
	}
	defer w.Close()
	connections, err := bridge.Connections(w.Sim, tcp.Config{})
	if err != nil {
		t.Fatal(err)
	}
	f, err := wasm.New(wasm.Config{Module: m, Args: []string{"peer", "leaks"}, Dir: "/data", Extensions: []func() wasm.Extension{connections}})
	if err != nil {
		t.Fatal(err)
	}
	id := w.AddNode("alone", f)
	w.run()
	want := []string{"nobody accepted it true", "the listener was gone true", "gave up true", "nobody came true"}
	if out := w.output(id); !slices.Equal(out, want) {
		t.Errorf("%q", out)
	}
}

func TestNoConnectionsWithoutTheExtension(t *testing.T) {
	w := newWorld(t, 1, net.LAN(), time.Minute)
	m, err := peer()
	if err != nil {
		t.Fatal(err)
	}
	f, err := wasm.New(wasm.Config{Module: m, Args: []string{"peer", "no-net"}})
	if err != nil {
		t.Fatal(err)
	}
	w.AddNode("alone", f)
	if res := w.Run(); res.Failure == nil || !strings.Contains(res.Failure.Msg, `does not offer "net.hostname"`) {
		t.Error(res.Failure)
	}
}

func TestWorkloadIsRecorded(t *testing.T) {
	w := newWorld(t, 1, net.LAN(), time.Minute)
	rec := history.NewRecorder(w.Now)
	id := w.add("client", "client", bridge.Workload(rec, nil))
	w.At(450*time.Millisecond, "stop", w.Stop)
	w.run()
	h := rec.History()
	if err := h.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(h) != 4 {
		t.Fatalf("%d operations", len(h))
	}
	want := history.Op{
		Client: int(id), Call: history.Call{Do: history.Write, Key: "k", Value: "0"}, Outcome: history.OK, Reply: history.Reply{OK: true, Value: "v"},
		Invoke: history.Moment{Pos: 1, At: 100 * time.Millisecond}, Return: history.Moment{Pos: 2, At: 110 * time.Millisecond},
	}
	if h[0] != want {
		t.Errorf("%+v, want %+v", h[0], want)
	}
	if h[1].Outcome != history.Fail || h[1].Note != "no" || h[2].Outcome != history.Info || h[2].Note != "who knows" || h[2].Pending() {
		t.Errorf("%+v, %+v", h[1], h[2])
	}
}

func TestConnectionsChecksItsConfig(t *testing.T) {
	if _, err := bridge.Connections(nil, tcp.Config{Buffer: -1}); err == nil {
		t.Error("a negative buffer was accepted")
	}
	w := newWorld(t, 1, net.LAN(), time.Minute)
	twice, err := bridge.Connections(w.Sim, tcp.Config{})
	if err != nil {
		t.Fatal(err)
	}
	m, err := peer()
	if err != nil {
		t.Fatal(err)
	}
	_, err = wasm.New(wasm.Config{Module: m, Extensions: []func() wasm.Extension{twice, twice}})
	if err == nil || !strings.Contains(err.Error(), "defined twice") {
		t.Errorf("err = %v", err)
	}
}
