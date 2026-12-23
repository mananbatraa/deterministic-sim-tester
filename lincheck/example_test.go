package lincheck_test

import (
	"fmt"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/history"
	"github.com/mananbatraa/deterministic-sim-tester/lincheck"
)

func Example() {
	now := time.Duration(0) // in a simulation: history.NewRecorder(s.Now)
	rec := history.NewRecorder(func() time.Duration { now += time.Millisecond; return now })
	answer := func(id int, reply history.Reply) {
		if err := rec.OK(id, reply); err != nil {
			panic(err)
		}
	}

	write := rec.Invoke(1, history.Call{Do: history.Write, Key: "x", Value: "new"})
	first := rec.Invoke(2, history.Call{Do: history.Read, Key: "x"})
	answer(first, history.Reply{Value: "new", OK: true})
	second := rec.Invoke(2, history.Call{Do: history.Read, Key: "x"})
	answer(second, history.Reply{Value: "old", OK: true})
	answer(write, history.Reply{})

	res, err := lincheck.Check(lincheck.Register("old"), rec.History(), lincheck.Options{})
	if err != nil {
		panic(err)
	}
	fmt.Println(res.Verdict)
	fmt.Print(res.Counterexample().Explain())
	// Output:
	// not linearizable
	// register "x" is not linearizable.
	// No order explains the reply to
	//   #2 c2 [4ms, 5ms] read(x) = "old"
	// The longest order that is possible:
	//   #0 c1 [1ms, ...] write(x, "new") = ?
	//   #1 c2 [2ms, 3ms] read(x) = "new"
	// The state is then "new", #2 has to be next, and none of these can be:
	//   #2 c2 [4ms, 5ms] read(x) = "old"
}
