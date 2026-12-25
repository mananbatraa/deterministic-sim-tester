// Package relay carries connections from one network to another, like the sidecar proxy of a
// service mesh. A program that insists on dialing with package net reaches the simulated
// network through it, without a change: package net has a loopback of its own on wasip1.
package relay

import (
	"context"
	"io"
	"net"
	"sync"
	"time"
)

// Dial opens the connection to the other side.
type Dial func(ctx context.Context) (net.Conn, error)

// Serve accepts connections from l and connects each of them with one from dial, which may take up
// to timeout. It returns when l is closed.
func Serve(l net.Listener, timeout time.Duration, dial Dial) error {
	for {
		near, err := l.Accept()
		if err != nil {
			return err
		}
		go carry(near, timeout, dial)
	}
}

func carry(near net.Conn, timeout time.Duration, dial Dial) {
	defer func() { _ = near.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	far, err := dial(ctx)
	cancel()
	if err != nil {
		return // the caller sees that the connection ends
	}
	defer func() { _ = far.Close() }()
	// When one side has ended, so has the connection. HTTP does not use half of one.
	var once sync.Once
	ended := make(chan struct{})
	for _, way := range [][2]net.Conn{{near, far}, {far, near}} {
		go func() {
			_, _ = io.Copy(way[1], way[0])
			once.Do(func() { close(ended) })
		}()
	}
	<-ended
}
