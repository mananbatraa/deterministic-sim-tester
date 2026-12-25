//go:build wasip1

package guest

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"sync"
	"unsafe"
)

//go:wasmimport dst call
func hostCall(name string, req unsafe.Pointer, reqLen uint32) int64

//go:wasmimport dst take
func hostTake(dst unsafe.Pointer)

// calling is held from a host call until its answer has been fetched. The host keeps only one answer, and the
// memory for it is allocated in between: that can start the garbage collector, which lets other goroutines run.
var calling sync.Mutex

// Call asks the host for something. The harness defines what there is (Config.Calls of
// package wasm). It takes no virtual time.
func Call(name string, req []byte) ([]byte, error) {
	calling.Lock()
	defer calling.Unlock()
	n := hostCall(name, unsafe.Pointer(unsafe.SliceData(req)), uint32(len(req)))
	failed := n < 0
	if failed {
		n = ^n
	}
	answer := make([]byte, n)
	if n > 0 {
		hostTake(unsafe.Pointer(unsafe.SliceData(answer)))
	}
	if failed {
		return nil, errors.New(string(answer))
	}
	return answer, nil
}

// Failf reports a broken assertion, which fails the run. The program continues until it
// next sleeps.
func Failf(format string, args ...any) {
	// This call always exists and has no answer.
	_, _ = Call("dst.fail", fmt.Appendf(nil, format, args...))
}

// Buggify reports whether to take a rare path now that is correct but unusual. name
// identifies the place in the code. It is false unless a fault plan turns it on; see
// Context.Buggify of package sim.
func Buggify(name string) bool {
	answer, _ := Call("dst.buggify", []byte(name)) // always exists
	return len(answer) > 0
}

// Channels of the inbox, as in package wasm.
const (
	channelHarness = iota
	channelConnections
	channelSignals
)

// inbox distributes the frames that come from outside.
var inbox struct {
	start  sync.Once
	mu     sync.Mutex
	frames [][]byte      // for Recv
	more   chan struct{} // has a value if there may be frames
}

// receiving starts the goroutine that reads the inbox. From then on the Go runtime does not
// notice any more if all other goroutines are blocked for good.
func receiving() {
	inbox.start.Do(func() {
		inbox.more = make(chan struct{}, 1)
		go func() {
			// The descriptor does not block, so the runtime waits for it together with the
			// timers.
			r := bufio.NewReader(os.NewFile(3, "inbox"))
			for {
				channel, frame, err := readFrame(r)
				if err != nil {
					panic(fmt.Errorf("guest: the inbox is broken: %w", err))
				}
				if channel == channelConnections {
					connectionFrame(frame)
					continue
				}
				if channel == channelSignals {
					termination.once.Do(func() { close(termination.asked) })
					continue
				}
				inbox.mu.Lock()
				inbox.frames = append(inbox.frames, frame)
				inbox.mu.Unlock()
				wake()
			}
		}()
	})
}

func wake() {
	select {
	case inbox.more <- struct{}{}:
	default:
	}
}

func readFrame(r io.Reader) (channel byte, frame []byte, err error) {
	var head [5]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, nil, err
	}
	frame = make([]byte, binary.LittleEndian.Uint32(head[:]))
	_, err = io.ReadFull(r, frame)
	return head[4], frame, err
}

// termination is what [Terminated] waits for.
var termination = struct {
	asked chan struct{}
	once  sync.Once // closes asked
}{asked: make(chan struct{})}

// Terminated returns a channel that is closed when somebody asks the program to end, like
// signal.NotifyContext with SIGTERM, which never comes in a simulation. A program that has not
// called it by then ends without warning. One that has should end by itself, and is killed if
// that takes too long.
func Terminated() <-chan struct{} {
	_, _ = Call("dst.signals", nil) // always exists
	receiving()
	return termination.asked
}

// Recv waits for the next frame that the harness sends (Guest.Post of package wasm).
// Other goroutines continue meanwhile. Frames arrive in order, and each goes to one
// caller.
func Recv() []byte {
	receiving()
	for {
		inbox.mu.Lock()
		if len(inbox.frames) > 0 {
			frame := inbox.frames[0]
			inbox.frames = inbox.frames[1:]
			left := len(inbox.frames)
			inbox.mu.Unlock()
			if left > 0 {
				wake() // somebody else
			}
			return frame
		}
		inbox.mu.Unlock()
		<-inbox.more
	}
}
