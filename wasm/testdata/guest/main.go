//go:build wasip1

// Command guest has one small program for each thing that the tests of the engine look
// at. The first argument selects it.
package main

import (
	"context"
	"crypto/rand"
	"fmt"
	"log"
	mrand "math/rand/v2"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/mananbatraa/deterministic-sim-tester/guest"
)

//go:wasmimport wasi_snapshot_preview1 fd_advise
func fdAdvise(fd int32, offset, size int64, advice int32) uint32

//go:wasmimport wasi_snapshot_preview1 poll_oneoff
func pollOneoff(in, out unsafe.Pointer, n uint32, events unsafe.Pointer) uint32

//go:wasmimport wasi_snapshot_preview1 random_get
func randomGet(buf uintptr32, n uint32) uint32

//go:wasmimport wasi_snapshot_preview1 fd_write
func fdWrite(fd int32, iovs uintptr32, n uint32, written unsafe.Pointer) uint32

type uintptr32 = uint32

func main() {
	run, ok := programs[os.Args[1]]
	if !ok {
		log.Fatalf("no program %q", os.Args[1])
	}
	run()
}

var programs = map[string]func(){
	"hello": func() {
		fmt.Println("hello", os.Args[2:], os.Getenv("NAME"), len(os.Environ()))
		fmt.Fprintln(os.Stderr, "to stderr")
		fmt.Print("no newline")
	},
	"clocks": func() {
		start := time.Now()
		fmt.Println(start.UTC().Format(time.RFC3339Nano))
		time.Sleep(1500 * time.Millisecond)
		now := time.Now()
		fmt.Println(now.Sub(start), now.Round(0).Sub(start.Round(0)))
	},
	"goroutines": goroutines,
	"select": func() {
		// Both are ready, so the runtime picks one at random.
		a, b := make(chan string, 64), make(chan string, 64)
		for range 64 {
			a <- "a"
			b <- "b"
		}
		var got strings.Builder
		for range 64 {
			select {
			case s := <-a:
				got.WriteString(s)
			case s := <-b:
				got.WriteString(s)
			}
		}
		fmt.Println(got.String())
	},
	"maps": func() {
		m := map[int]bool{}
		for i := range 50 {
			m[i] = true
		}
		for k := range m {
			fmt.Print(k, " ")
		}
		fmt.Println()
	},
	"random": func() {
		b := make([]byte, 16)
		if _, err := rand.Read(b); err != nil {
			panic(err)
		}
		fmt.Printf("%x %d\n", b, mrand.Uint64())
	},
	"ticker": func() {
		start := time.Now()
		tick := time.NewTicker(100 * time.Millisecond)
		defer tick.Stop()
		for range 5 {
			fmt.Println((<-tick.C).Sub(start))
		}
	},
	"deadline": func() {
		start := time.Now()
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		defer cancel()
		select {
		case <-ctx.Done():
			fmt.Println(ctx.Err(), time.Since(start))
		case <-time.After(time.Second):
			fmt.Println("late")
		}
	},
	"garbage": func() {
		var keep [][]byte
		for i := range 2000 {
			b := make([]byte, 64<<10)
			b[0] = byte(i)
			if i%100 == 0 {
				keep = append(keep, b)
			}
		}
		var st runtime.MemStats
		runtime.ReadMemStats(&st)
		fmt.Println("collected", st.NumGC > 0, "kept", len(keep))
		time.Sleep(time.Millisecond)
		fmt.Println("cycles", st.NumGC, "heap", st.HeapAlloc)
	},
	"panic": func() {
		log.Print("panic: not this one")
		var m map[string]int
		m["x"] = 1
	},
	"panic-value": func() {
		time.Sleep(time.Second)
		panic(fmt.Errorf("two\nlines"))
	},
	"exit":     func() { fmt.Print("bye"); fmt.Fprintln(os.Stderr, "panic: not really"); os.Exit(3) },
	"exit-2":   func() { os.Exit(2) },
	"exit-neg": func() { os.Exit(-1) },
	"deadlock": func() {
		time.Sleep(time.Second)
		var mu sync.Mutex
		mu.Lock()
		mu.Lock()
	},
	"goexit": func() { runtime.Goexit() },
	"spin": func() {
		start := time.Now()
		for time.Since(start) < time.Second {
			runtime.Gosched()
		}
	},
	"loop": func() {
		time.Sleep(time.Second)
		for i := 0; ; i++ {
			sink = i
		}
	},
	"memory": func() {
		var keep [][]byte
		for {
			keep = append(keep, make([]byte, 1<<20))
			sink = len(keep)
		}
	},
	"trap":  func() { sink = int(*(*byte)(unsafe.Add(unsafe.Pointer(&sink), 0xf0000000))) },
	"stack": func() { debug.SetMaxStack(1 << 20); sink = deep(0) },
	"files": func() {
		_, err := os.ReadFile("/etc/passwd")
		fmt.Println(err)
		_, err = os.Stat("/etc")
		fmt.Println(err)
		_, err = time.LoadLocation("Europe/Vienna")
		fmt.Println(err)
		n, err := os.Stdin.Read(make([]byte, 10))
		fmt.Println(n, err)
		st, err := os.Stdout.Stat()
		fmt.Println(st.Mode()&os.ModeCharDevice != 0, err)
		_, err = os.Stdout.Seek(0, 1)
		fmt.Println(err != nil)
		fmt.Println(os.NewFile(9, "nine").Close())
	},
	"create":      func() { _, err := os.Create("x"); fmt.Println("still here", err) },
	"unsupported": func() { fdAdvise(0, 0, 0, 0); fmt.Println("still here") },
	"badpointers": func() {
		var n uint32
		fmt.Println(randomGet(0xffffff00, 0x200))
		fmt.Println(fdWrite(1, 0xffffff00, 1000, unsafe.Pointer(&n)))
		// 32 bits are not enough for the length of this list.
		var buf [8]byte
		fmt.Println(fdWrite(1, uint32(uintptr(unsafe.Pointer(&buf))), 1<<29+1, unsafe.Pointer(&n)))
		fmt.Println(pollOneoff(unsafe.Pointer(&n), unsafe.Pointer(&n), 0, unsafe.Pointer(&n)))
	},
	"longlines": func() {
		fmt.Println(strings.Repeat("x", 200_000))
		fmt.Print(strings.Repeat("y", 64<<10)) // as long as a line can be
		fmt.Println()
		fmt.Println("short")
	},
	"echo": func() {
		start := time.Now()
		go func() {
			for {
				time.Sleep(400 * time.Millisecond)
				fmt.Println("tick", time.Since(start))
			}
		}()
		for {
			frame, err := guest.Recv()
			if err != nil {
				panic(err)
			}
			fmt.Printf("got %q at %v\n", frame, time.Since(start))
			if string(frame) == "quit" {
				return
			}
		}
	},
	"recv": func() {
		frame, err := guest.Recv()
		fmt.Printf("%q %v\n", frame, err)
	},
	"busy": func() { // is not waiting when frames arrive
		time.Sleep(time.Second)
		for range 3 {
			frame, err := guest.Recv()
			fmt.Printf("%q %v\n", frame, err)
		}
	},
	"calls": func() {
		answer, err := guest.Call("upper", []byte("text"))
		fmt.Printf("%q %v\n", answer, err)
		answer, err = guest.Call("upper", nil)
		fmt.Printf("%q %v\n", answer, err)
		answer, err = guest.Call("refuse", nil)
		fmt.Printf("%q %v\n", answer, err)
		_, err = guest.Call("missing", nil)
		fmt.Println(err)
	},
	"call": func() {
		if _, err := guest.Call(os.Args[2], nil); err != nil {
			panic(err)
		}
		fmt.Println("after the call")
	},
	"reuse": func() { // the buffer of a request
		buf := []byte("one")
		_, _ = guest.Call("keep", buf)
		copy(buf, "two")
		_, _ = guest.Call("keep", buf)
	},
	"call-sleep": func() {
		_, _ = guest.Call(os.Args[2], nil)
		time.Sleep(time.Second)
	},
	"assert": func() {
		time.Sleep(time.Second)
		guest.Failf("%d is not %d", 1, 2)
		time.Sleep(time.Second)
		fmt.Println("never printed")
	},
	"polls": polls,
	"forever": func() {
		for i := 0; ; i++ {
			fmt.Println("round", i)
			time.Sleep(time.Second)
		}
	},
}

var sink int

func deep(n int) int { return deep(n+1) + n }

func goroutines() {
	var mu sync.Mutex
	var order []int
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Go(func() {
			for range 5 {
				time.Sleep(time.Duration(mrand.IntN(1000)) * time.Millisecond)
				mu.Lock()
				order = append(order, i)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	fmt.Println(order)
}

// polls uses what the Go runtime does not: absolute deadlines, several clocks and
// descriptors at once.
func polls() {
	type sub struct {
		userdata uint64
		kind     uint64
		idOrFD   uint64
		timeout  uint64
		_        uint64
		flags    uint64
	}
	type event struct {
		userdata uint64
		errno    uint16
		kind     uint8
		nbytes   uint64
		flags    uint64
	}
	start := time.Now()
	poll := func(subs ...sub) {
		out := make([]event, len(subs))
		var n uint32
		code := pollOneoff(unsafe.Pointer(&subs[0]), unsafe.Pointer(&out[0]), uint32(len(subs)), unsafe.Pointer(&n))
		var got []string
		for _, e := range out[:n] {
			got = append(got, fmt.Sprintf("%d/%d/%d/%d", e.userdata, e.kind, e.errno, e.flags))
		}
		fmt.Println(code, got, time.Since(start))
	}
	ms := uint64(time.Millisecond)
	poll(sub{userdata: 2, idOrFD: 1, timeout: 20 * ms}, sub{userdata: 3, idOrFD: 0, timeout: 20 * ms}, sub{userdata: 1, idOrFD: 1, timeout: 30 * ms})
	wall := uint64(time.Now().Add(50 * time.Millisecond).UnixNano())
	poll(sub{userdata: 4, idOrFD: 0, timeout: wall, flags: 1})
	poll(sub{userdata: 5, idOrFD: 0, timeout: 1, flags: 1})
	poll(sub{userdata: 6, idOrFD: 1, timeout: uint64(time.Second) + 100*ms, flags: 1})
	poll(sub{userdata: 7, kind: 1, idOrFD: 0}, sub{userdata: 8, kind: 2, idOrFD: 1}, sub{userdata: 9, kind: 1, idOrFD: 77}, sub{userdata: 10, idOrFD: 1, timeout: 1})
	poll(sub{userdata: 11, idOrFD: 7})
	poll(sub{userdata: 12, kind: 9})
	poll(sub{userdata: 13, kind: 1, idOrFD: 3}, sub{userdata: 14, idOrFD: 1, timeout: ^uint64(0)})
}
