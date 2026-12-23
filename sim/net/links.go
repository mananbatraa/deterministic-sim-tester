package net

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
)

// Link is one direction between two different nodes.
type Link struct {
	// From sends and To receives.
	From, To sim.NodeID
}

// String formats the link as "n0>n1".
func (l Link) String() string { return l.From.String() + ">" + l.To.String() }

// MarshalText implements encoding.TextMarshaler with the format of String.
func (l Link) MarshalText() ([]byte, error) {
	if err := l.validate(); err != nil {
		return nil, fmt.Errorf("net: %w", err)
	}
	return []byte(l.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (l *Link) UnmarshalText(text []byte) error {
	from, to, _ := strings.Cut(string(text), ">")
	a, okA := parseNode(from)
	b, okB := parseNode(to)
	got := Link{a, b}
	if !okA || !okB || got.validate() != nil {
		return fmt.Errorf(`net: %q is not a link such as "n0>n1"`, text)
	}
	*l = got
	return nil
}

// parseNode reads a node ID in the exact form that its String method writes.
func parseNode(s string) (sim.NodeID, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "n"))
	id := sim.NodeID(n)
	return id, err == nil && id.String() == s
}

func (l Link) validate() error {
	if l.From < 0 || l.To < 0 {
		return fmt.Errorf("link %v has a negative node", l)
	}
	if l.From == l.To {
		return fmt.Errorf("link %v connects a node to itself", l)
	}
	return nil
}

func validateLinks(links []Link) error {
	if len(links) == 0 {
		return errors.New("no links given")
	}
	for _, l := range links {
		if err := l.validate(); err != nil {
			return err
		}
	}
	return nil
}

func compareLinks(a, b Link) int {
	return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To))
}

// normalize sorts links and removes duplicates.
func normalize(links []Link) []Link {
	slices.SortFunc(links, compareLinks)
	return slices.Compact(links)
}

func formatLinks(links []Link) string {
	names := make([]string, len(links))
	for i, l := range links {
		names[i] = l.String()
	}
	return strings.Join(names, " ")
}

// OneWay returns the links from every node in from to every node in to. Cut
// them for an asymmetric partition: to can still be heard, but hears nothing.
func OneWay(from, to []sim.NodeID) []Link {
	var links []Link
	for _, a := range from {
		for _, b := range to {
			if a != b {
				links = append(links, Link{a, b})
			}
		}
	}
	return normalize(links)
}

// Between returns the links in both directions between the nodes of a and the
// nodes of b.
func Between(a, b []sim.NodeID) []Link {
	return normalize(append(OneWay(a, b), OneWay(b, a)...))
}

// Split returns the links to cut so that nodes can only talk within their
// groups: every link between two nodes that are both in some group but have no
// group in common. A node in no group keeps all its links, and a node in two
// groups talks to both, which makes it a bridge.
func Split(groups ...[]sim.NodeID) []Link {
	together := func(a, b sim.NodeID) bool {
		for _, g := range groups {
			if slices.Contains(g, a) && slices.Contains(g, b) {
				return true
			}
		}
		return false
	}
	var links []Link
	for i, g := range groups {
		for _, h := range groups[i+1:] {
			for _, l := range Between(g, h) {
				if !together(l.From, l.To) {
					links = append(links, l)
				}
			}
		}
	}
	return normalize(links)
}

// Isolate returns the links that connect node to the others, in both
// directions.
func Isolate(node sim.NodeID, nodes []sim.NodeID) []Link {
	return Between([]sim.NodeID{node}, nodes)
}

// Bridge returns the links to cut so that the sides a and b can reach each
// other only through the node bridge, which sees everyone.
func Bridge(a []sim.NodeID, bridge sim.NodeID, b []sim.NodeID) []Link {
	return Split(append(slices.Clone(a), bridge), append(slices.Clone(b), bridge))
}

// Ring returns the links to cut so that every node reaches only its nearest
// neighbours in the order given, just enough of them on each side to form a
// majority with it. Everybody sees a majority but no two nodes see the same
// one, which breaks naive quorum logic. Fewer than four nodes stay fully
// connected.
func Ring(nodes []sim.NodeID) []Link {
	reach := (len(nodes)/2 + 1) / 2
	var links []Link
	for i, a := range nodes {
		for j, b := range nodes {
			d := max(i-j, j-i)
			if min(d, len(nodes)-d) > reach && a != b {
				links = append(links, Link{a, b})
			}
		}
	}
	return normalize(links)
}
