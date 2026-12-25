package report

import "testing"

func TestKeys(t *testing.T) {
	for _, tt := range []struct{ key, kind string }{
		{"hot.1", Hot}, {"once.ann.12", Once}, {"brief.0", Brief}, {"other", "other"}, {"", ""},
	} {
		if got := KindOf(tt.key); got != tt.kind {
			t.Errorf("KindOf(%q) = %q", tt.key, got)
		}
		if got, inTrouble := Key(tt.key); got != tt.key || inTrouble {
			t.Errorf("Key(%q) = %q, %v", tt.key, got, inTrouble)
		}
		if got, inTrouble := Key(Unsettled(tt.key)); got != tt.key || !inTrouble {
			t.Errorf("Key(Unsettled(%q)) = %q, %v", tt.key, got, inTrouble)
		}
	}
}

// Everything else relies on this shape: every shard has one node that starts as its primary, and a replica.
func TestLayout(t *testing.T) {
	names, addresses := map[string]bool{}, map[string]bool{}
	primaries, replicas := map[string]int{}, map[string]int{}
	for i, m := range Layout {
		names[m.Name], addresses[Address(i)] = true, true
		if m.Primary {
			primaries[m.Shard]++
		} else {
			replicas[m.Shard]++
		}
	}
	if len(names) != len(Layout) || len(addresses) != len(Layout) {
		t.Errorf("names %v, addresses %v", names, addresses)
	}
	for shard := range replicas {
		if primaries[shard] != 1 {
			t.Errorf("shard %s starts with %d primaries", shard, primaries[shard])
		}
	}
	if len(primaries) != len(replicas) {
		t.Errorf("primaries %v, replicas %v", primaries, replicas)
	}
}
