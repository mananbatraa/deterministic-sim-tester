package relay

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// serve starts a relay and returns its address.
func serve(t *testing.T, timeout time.Duration, dial Dial) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ended := make(chan error)
	go func() { ended <- Serve(l, timeout, dial) }()
	t.Cleanup(func() {
		_ = l.Close()
		if err := <-ended; !errors.Is(err, net.ErrClosed) {
			t.Errorf("Serve = %v", err)
		}
	})
	return l.Addr().String()
}

func TestHTTPGoesThrough(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(w, r.Body)
	}))
	defer srv.Close()
	var dials atomic.Int32
	address := serve(t, time.Second, func(ctx context.Context) (net.Conn, error) {
		dials.Add(1)
		return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
	})
	client := &http.Client{Transport: &http.Transport{}, Timeout: 10 * time.Second}
	defer client.CloseIdleConnections()
	for _, body := range []string{"short", strings.Repeat("long", 1<<18)} {
		resp, err := client.Post("http://"+address, "text/plain", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		got, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil || string(got) != body {
			t.Errorf("%d bytes came back as %d, %v", len(body), len(got), err)
		}
	}
	if dials.Load() != 1 {
		t.Errorf("%d connections, although one can be used again", dials.Load())
	}
}

// When one side ends the connection, the other one learns of it.
func TestTheEndGoesThrough(t *testing.T) {
	for _, side := range []string{"near", "far"} {
		farEnd := make(chan net.Conn, 1)
		address := serve(t, time.Second, func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			farEnd <- b
			return a, nil
		})
		near, err := net.Dial("tcp", address)
		if err != nil {
			t.Fatal(err)
		}
		far := <-farEnd
		closed, other := near, far
		if side == "far" {
			closed, other = far, near
		}
		_ = closed.Close()
		_ = other.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := other.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
			t.Errorf("the %s side has ended, and the other reads %v", side, err)
		}
		_ = other.Close()
	}
}

func TestNobodyThere(t *testing.T) {
	address := serve(t, 10*time.Millisecond, func(ctx context.Context) (net.Conn, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	})
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Errorf("read: %v", err)
	}
}
