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

// Call asks the host for something. The harness defines what there is (Config.Calls of
// package wasm). It takes no virtual time.
func Call(name string, req []byte) ([]byte, error) {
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

var inbox struct {
	sync.Mutex
	r *bufio.Reader
}

// Recv waits for the next frame that the harness sends (Guest.Post of package wasm).
// Other goroutines continue meanwhile. Frames arrive in order, and each goes to one
// caller.
func Recv() ([]byte, error) {
	inbox.Lock()
	defer inbox.Unlock()
	if inbox.r == nil {
		// The descriptor does not block, so the runtime waits for it together with the
		// timers.
		inbox.r = bufio.NewReader(os.NewFile(3, "inbox"))
	}
	var head [4]byte
	if _, err := io.ReadFull(inbox.r, head[:]); err != nil {
		return nil, fmt.Errorf("guest: receive: %w", err)
	}
	frame := make([]byte, binary.LittleEndian.Uint32(head[:]))
	if _, err := io.ReadFull(inbox.r, frame); err != nil {
		return nil, fmt.Errorf("guest: receive: %w", err)
	}
	return frame, nil
}
