package net

import (
	"slices"
	"strings"
	"testing"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

func ids(xs ...sim.NodeID) []sim.NodeID { return xs }

// matrix draws who can send to whom with links cut: one row per sender, one
// column per receiver.
func matrix(n int, cut []Link) string {
	var rows []string
	for from := range n {
		row := ""
		for to := range n {
			switch {
			case from == to:
				row += "-"
			case slices.Contains(cut, Link{sim.NodeID(from), sim.NodeID(to)}):
				row += "."
			default:
				row += "x"
			}
		}
		rows = append(rows, row)
	}
	return strings.Join(rows, " ")
}

func TestPartitionShapes(t *testing.T) {
	all := ids(0, 1, 2, 3, 4)
	for _, tt := range []struct {
		name string
		cut  []Link
		want string
	}{
		{"nothing", nil, "-xxxx x-xxx xx-xx xxx-x xxxx-"},
		{"majority and minority", Split(ids(0, 1), ids(2, 3, 4)), "-x... x-... ..-xx ..x-x ..xx-"},
		{"three groups", Split(ids(0), ids(1, 2), ids(3, 4)), "-.... .-x.. .x-.. ...-x ...x-"},
		{"all alone", Split(ids(0), ids(1), ids(2), ids(3), ids(4)), "-.... .-... ..-.. ...-. ....-"},
		{"one group", Split(all), "-xxxx x-xxx xx-xx xxx-x xxxx-"},
		{"no group", Split(), "-xxxx x-xxx xx-xx xxx-x xxxx-"},
		{"unlisted node keeps its links", Split(ids(0, 1), ids(3, 4)), "-xx.. x-x.. xx-xx ..x-x ..xx-"},
		{"overlapping groups", Split(ids(0, 1, 2), ids(2, 3, 4)), "-xx.. x-x.. xx-xx ..x-x ..xx-"},
		{"pair together in one of its groups", Split(ids(0, 1), ids(1, 2), ids(0, 2)), "-xxxx x-xxx xx-xx xxx-x xxxx-"},
		{"bridge", Bridge(ids(0, 1), 2, ids(3, 4)), "-xx.. x-x.. xx-xx ..x-x ..xx-"},
		{"bridge listed on a side too", Bridge(ids(0, 1, 2), 2, ids(3, 4)), "-xx.. x-x.. xx-xx ..x-x ..xx-"},
		{"isolate", Isolate(1, all), "-.xxx .-... x.-xx x.x-x x.xx-"},
		{"deaf node", OneWay(ids(0, 1, 2, 4), ids(3)), "-xx.x x-x.x xx-.x xxx-x xxx.-"},
		{"mute node", OneWay(ids(3), all), "-xxxx x-xxx xx-xx ...-. xxxx-"},
		{"between", Between(ids(0), ids(1, 2)), "-..xx .-xxx .x-xx xxx-x xxxx-"},
		{"ring", Ring(all), "-x..x x-x.. .x-x. ..x-x x..x-"},
		{"ring in another order", Ring(ids(0, 2, 4, 1, 3)), "-.xx. .-.xx x.-.x xx.-. .xx.-"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := matrix(5, tt.cut); got != tt.want {
				t.Errorf("got  %s\nwant %s", got, tt.want)
			}
			if !slices.IsSortedFunc(tt.cut, compareLinks) || len(slices.Compact(slices.Clone(tt.cut))) != len(tt.cut) {
				t.Errorf("links are not sorted and unique: %v", tt.cut)
			}
		})
	}
}

func TestRingGivesEveryoneADifferentMajority(t *testing.T) {
	for n := range 12 {
		nodes := make([]sim.NodeID, n)
		for i := range nodes {
			nodes[i] = sim.NodeID(i)
		}
		cut := Ring(nodes)
		if n < 4 && len(cut) > 0 {
			t.Errorf("%d nodes: cut %v", n, cut)
		}
		seen := map[string]bool{}
		for _, a := range nodes {
			view := ""
			size := 0
			for _, b := range nodes {
				there, back := slices.Contains(cut, Link{a, b}), slices.Contains(cut, Link{b, a})
				if there != back {
					t.Errorf("%d nodes: %v and %v are cut in one direction", n, a, b)
				}
				if !there {
					view += b.String()
					size++
				}
			}
			if size <= n/2 {
				t.Errorf("%d nodes: %v sees only %d", n, a, size)
			}
			if n >= 4 && seen[view] {
				t.Errorf("%d nodes: two nodes see %s", n, view)
			}
			seen[view] = true
		}
	}
}

func TestShapesLeaveTheirArgumentsAlone(t *testing.T) {
	a := append(make([]sim.NodeID, 0, 10), 1, 0)
	b := append(make([]sim.NodeID, 0, 10), 4, 3)
	Bridge(a, 2, b)
	Split(a, b)
	if !slices.Equal(a, ids(1, 0)) || !slices.Equal(b, ids(4, 3)) || a[:3][2] != 0 || b[:3][2] != 0 {
		t.Fatalf("arguments changed: %v %v", a[:3], b[:3])
	}
}
