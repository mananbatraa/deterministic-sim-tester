//go:build wasip1

package main

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"log/slog"
	"net"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/guest"
	"github.com/mananbatraa/deterministic-sim-tester/guests/raftkv/relay"
	"github.com/mananbatraa/deterministic-sim-tester/targets/dcache/report"
	"github.com/mananbatraa/distributed-cache/internal/config"
	"github.com/mananbatraa/distributed-cache/internal/node"
)

// settings returns the command line of a node.
func settings(bug, self string) ([]string, error) {
	i := slices.IndexFunc(report.Layout, func(m report.Member) bool { return m.Name == self })
	if i < 0 {
		return nil, fmt.Errorf("no node %q in the layout", self)
	}
	m, role := report.Layout[i], "replica"
	if m.Primary {
		role = "primary"
	}
	var seeds []string
	for j, other := range report.Layout {
		if other.Primary {
			seeds = append(seeds, report.Address(j))
		}
	}
	args := []string{
		"--node-id=" + m.Name, "--addr=" + report.Address(i), "--advertise-addr=" + report.Address(i),
		"--cluster=true", "--shard=" + m.Shard, "--role=" + role, "--seeds=" + strings.Join(seeds, ","),
		"--metrics-addr=", "--shards=4",
	}
	switch bug {
	case report.Evicts:
		args = append(args, fmt.Sprintf("--maxmemory=%d", report.Memory))
	case report.HastyDetector:
		args = append(args, "--fail-timeout=600ms")
	}
	return args, nil
}

// serve does what cmd/dcache does.
func serve(bug string) error {
	self := guest.Hostname()
	if err := sidecars(self); err != nil {
		return err
	}
	args, err := settings(bug, self)
	if err != nil {
		return err
	}
	cfg, err := config.Load(args, func(string) string { return "" })
	if err != nil {
		return err
	}
	n, err := node.Start(cfg, slog.New(slog.NewTextHandler(os.Stdout, &slog.HandlerOptions{
		ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
			if a.Key == slog.TimeKey {
				return slog.Attr{} // the trace has it
			}
			return a
		},
	})))
	if err != nil {
		return err
	}
	go watch(n)
	go leave(n)
	l, err := guest.Listen("tcp", port)
	if err != nil {
		return err
	}
	return relay.Serve(l, time.Second, func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", n.Addr())
	})
}

// leave does what cmd/dcache does after SIGTERM.
func leave(n *node.Node) {
	<-guest.Terminated()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := n.Shutdown(ctx); err != nil {
		// cmd/dcache ends with an error, too. That is allowed, so it is not one of the run.
		log.Printf("shutdown: %v", err)
	}
	os.Exit(0)
}

// watch reports the state of the node again and again.
func watch(n *node.Node) {
	for {
		b, err := json.Marshal(state(n))
		if err != nil {
			log.Panic(err)
		}
		if _, err := guest.Call(report.State, b); err != nil {
			log.Panic(err)
		}
		time.Sleep(report.Interval)
	}
}

func state(n *node.Node) report.Report {
	v := n.Cluster.View()
	r := report.Report{Role: string(v.Self.Role), Epoch: v.Self.Epoch, Primaries: map[string]string{}}
	for shard, m := range v.Primaries {
		r.Primaries[shard] = m.ID
	}
	for _, m := range v.Alive {
		r.Alive = append(r.Alive, m.ID)
	}
	for i := range n.Store.ShardCount() {
		items, _ := n.Store.SnapshotShard(i)
		for _, it := range items {
			r.Items = append(r.Items, report.Item{Key: it.Key, Value: string(it.Val), Expires: it.ExpireAt})
			if v.Ring.Owner([]byte(it.Key)) != v.Self.Shard {
				r.Foreign = append(r.Foreign, it.Key)
			}
		}
	}
	slices.SortFunc(r.Items, func(a, b report.Item) int { return cmp.Compare(a.Key, b.Key) })
	slices.Sort(r.Foreign)
	return r
}
