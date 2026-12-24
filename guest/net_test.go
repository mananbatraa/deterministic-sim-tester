//go:build wasip1

package guest

import (
	"net"
	"testing"

	"golang.org/x/net/nettest"
)

// The connections pass the tests that the Go project has for its own. They run inside of a
// simulation: see TestConformance in package bridge.
func TestConn(t *testing.T) {
	nettest.TestConn(t, func() (c1, c2 net.Conn, stop func(), err error) {
		l, err := Listen("tcp", ":0")
		if err != nil {
			return nil, nil, nil, err
		}
		defer func() { _ = l.Close() }()
		if c1, err = Dial("tcp", l.Addr().String()); err != nil {
			return nil, nil, nil, err
		}
		if c2, err = l.Accept(); err != nil {
			return nil, nil, nil, err
		}
		return c1, c2, func() { _ = c1.Close(); _ = c2.Close() }, nil
	})
}
