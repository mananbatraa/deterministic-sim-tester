package sim

import (
	"testing"
	"time"
)

type token struct{ Hop uint64 }

// BenchmarkEvents passes tokens around a five-node ring; one op is one event.
func BenchmarkEvents(b *testing.B) {
	for _, bc := range []struct {
		name string
		skip bool
	}{{"checked", false}, {"no-mutation-check", true}} {
		b.Run(bc.name, func(b *testing.B) {
			s, err := New(Config{MaxEvents: 1 << 62, SkipMutationCheck: bc.skip})
			if err != nil {
				b.Fatal(err)
			}
			for range 5 {
				s.AddNode("ring", always(&funcNode{
					start: func(ctx Context) { ctx.Send((ctx.ID()+1)%5, token{}) },
					receive: func(ctx Context, _ NodeID, msg Message) {
						ctx.Send((ctx.ID()+1)%5, token{msg.(token).Hop + 1})
					},
				}))
			}
			b.ReportAllocs()
			for b.Loop() {
				s.Step()
			}
			b.ReportMetric(float64(b.N)/b.Elapsed().Seconds(), "events/s")
			b.ReportMetric(s.Now().Seconds()/b.Elapsed().Seconds(), "virtual-s/s")
		})
	}
}

// BenchmarkTimerReset is the Raft follower pattern: every heartbeat cancels
// and re-arms the election timer.
func BenchmarkTimerReset(b *testing.B) {
	s, err := New(Config{MaxEvents: 1 << 62})
	if err != nil {
		b.Fatal(err)
	}
	var election TimerID
	s.AddNode("follower", always(&funcNode{
		start: func(ctx Context) { ctx.SetTimer(time.Millisecond, "heartbeat") },
		timer: func(ctx Context, _ TimerID, _ string) {
			ctx.CancelTimer(election)
			election = ctx.SetTimer(150*time.Millisecond, "election")
			ctx.SetTimer(time.Millisecond, "heartbeat")
		},
	}))
	b.ReportAllocs()
	for b.Loop() {
		s.Step()
	}
}
