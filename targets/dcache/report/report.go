// Package report is what the programs in guests/dcache and their harness in targets/dcache have in common:
// the layout of the cluster, the names of the mistakes, and what a node tells about itself. It is a
// package of its own because the programs are in another module, which should not need the simulator.
package report

import (
	"fmt"
	"strings"
	"time"
)

// State is the host call that takes a [Report] as JSON.
const State = "dcache.state"

// Names of the mistakes. An empty name is the correct version.
const (
	// ReadReplicas has clients read from replicas and take that for the latest value.
	ReadReplicas = "read-replicas"
	// NearCache has clients keep what they have read for a while.
	NearCache = "near-cache"
	// Evicts gives nodes so little memory that they evict keys.
	Evicts = "evicts"
	// HastyDetector declares nodes dead that were silent for little more than one round of gossip.
	HastyDetector = "hasty-detector"
	// Published changes nothing about the programs. They are built from distributed-cache as it was before the
	// mistakes that the simulator has found were fixed.
	Published = "published"
	// Restarts is the same with a later version: the one before planned restarts were made to keep all data.
	Restarts = "restarts"
)

// Memory is the limit of a node, in bytes, with [Evicts].
const Memory = 2000

// Interval is the time between two reports of a node.
const Interval = 100 * time.Millisecond

// Kinds of keys. Each has promises of its own.
const (
	// Hot is a prefix of keys that all clients write, read and delete.
	Hot = "hot"
	// Once is a prefix of keys that are written a single time and stay.
	Once = "once"
	// Brief is a prefix of keys whose values expire after [TTL].
	Brief = "brief"
)

// TTL is how long the values of [Brief] keys live.
const TTL = 300 * time.Millisecond

// Member is a node of the cluster as it is configured.
type Member struct {
	Name, Shard string
	// Primary is the role in which the node starts, every time.
	Primary bool
}

// Layout is the cluster: a shard with two replicas, and one with a single one.
var Layout = []Member{{"n0", "a", true}, {"n1", "a", false}, {"n2", "a", false}, {"n3", "b", true}, {"n4", "b", false}}

// Address returns the address at which the i-th node of the layout is reachable by the code under test. The
// loopback of a program for wasip1 cannot look up names, so every node has a number.
func Address(i int) string { return fmt.Sprintf("10.0.0.%d:6379", i+1) }

// KindOf returns the kind of a key.
func KindOf(key string) string {
	kind, _, _ := strings.Cut(key, ".")
	return kind
}

// unsettled marks keys in the history during the time in which almost everything may happen to them.
const unsettled = "?"

// Unsettled returns how an operation on key is recorded while the cluster has trouble. Afterwards it is
// recorded under the key itself, so that the checker for linearizability can tell them apart.
func Unsettled(key string) string { return unsettled + key }

// Key returns the key itself, and whether it was recorded during trouble.
func Key(recorded string) (key string, inTrouble bool) {
	return strings.CutPrefix(recorded, unsettled)
}

// Item is a key with its value.
type Item struct {
	Key, Value string
	// Expires is the time in Unix milliseconds, or 0.
	Expires int64 `json:",omitempty"`
}

// Report is the state of a node.
type Report struct {
	// Role is "primary" or "replica".
	Role  string
	Epoch uint64
	// Primaries has the primary of each shard, as the node sees it.
	Primaries map[string]string
	// Alive are the nodes that this one believes to be alive, itself included.
	Alive []string
	// Items are sorted by key.
	Items []Item
	// Foreign are the keys that belong to another shard.
	Foreign []string `json:",omitempty"`
}
