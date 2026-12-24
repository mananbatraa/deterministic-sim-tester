//go:build wasip1

package guest

import (
	"context"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/internal/wire"
)

// Addr is the address of a connection: the name of a node and a port.
type Addr struct {
	// Host is the name of the node.
	Host string
	// Port is the port.
	Port int
}

// Network returns "tcp".
func (Addr) Network() string { return "tcp" }

// String returns the address as net.Dial takes it.
func (a Addr) String() string { return net.JoinHostPort(a.Host, strconv.Itoa(a.Port)) }

// Hostname returns the name of the node on which the program runs.
func Hostname() string {
	name, err := Call(wire.Hostname, nil)
	if err != nil {
		panic(err) // the harness has no connections for this program
	}
	return string(name)
}

// request makes a host call with numbers and data, and returns n numbers.
func request(name string, n int, data []byte, args ...uint32) ([]uint32, error) {
	answer, err := Call(name, append(wire.Numbers(nil, args...), data...))
	if err != nil {
		return nil, err
	}
	code, rest, ok := wire.Cut(answer, 1)
	if ok && code[0] != 0 {
		return nil, syscall.Errno(code[0])
	}
	values, _, enough := wire.Cut(rest, n)
	if !ok || !enough {
		return nil, errors.New("guest: malformed answer of the host")
	}
	return values, nil
}

func opError(op string, local, remote net.Addr, err error) error {
	return &net.OpError{Op: op, Net: "tcp", Source: local, Addr: remote, Err: err}
}

func checkNetwork(network string) error {
	switch network {
	case "tcp", "tcp4", "tcp6":
		return nil
	}
	return net.UnknownNetworkError(network)
}

// splitAddr splits an address into host and port.
func splitAddr(address string) (string, uint16, error) {
	host, service, err := net.SplitHostPort(address)
	if err != nil {
		return "", 0, err
	}
	port, err := strconv.ParseUint(service, 10, 16)
	if err != nil {
		return "", 0, &net.AddrError{Err: "invalid port", Addr: address}
	}
	return host, uint16(port), nil
}

// table has everything that frames can be about.
var table struct {
	sync.Mutex
	conns     map[uint32]*Conn
	listeners map[uint32]*Listener
}

func register(h uint32, c *Conn) *Conn {
	c.handle, c.changed = h, make(chan struct{})
	table.Lock()
	defer table.Unlock()
	if table.conns == nil {
		table.conns = map[uint32]*Conn{}
	}
	table.conns[h] = c
	return c
}

func unregister(h uint32) {
	table.Lock()
	defer table.Unlock()
	delete(table.conns, h)
}

// connectionFrame handles a frame of package bridge. It must not block.
func connectionFrame(frame []byte) {
	kind := frame[0]
	head, rest, ok := wire.Cut(frame[1:], 1)
	if !ok {
		panic("guest: malformed frame")
	}
	if kind == wire.Accepted {
		accepted(head[0], rest)
		return
	}
	table.Lock()
	c := table.conns[head[0]]
	table.Unlock()
	if c == nil {
		return // closed meanwhile
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch kind {
	case wire.Opened:
		c.opened = true
	case wire.Received:
		c.unread = append(c.unread, rest...)
	case wire.Ended:
		c.ended = true
	case wire.Failed:
		code, _, _ := wire.Cut(rest, 1)
		c.failure = syscall.Errno(code[0])
	}
	c.change()
}

// Listener accepts connections. It is a net.Listener.
type Listener struct {
	handle uint32
	addr   Addr

	mu     sync.Mutex
	queue  []*Conn
	closed bool
	more   chan struct{} // closed and replaced when something changes
}

var (
	_ net.Listener = (*Listener)(nil)
	_ net.Conn     = (*Conn)(nil)
)

// Listen accepts connections from other nodes, as net.Listen does. The host in the
// address does not matter. Port 0 picks a free port.
func Listen(network, address string) (*Listener, error) {
	if err := checkNetwork(network); err != nil {
		return nil, opError("listen", nil, nil, err)
	}
	_, port, err := splitAddr(address)
	if err != nil {
		return nil, opError("listen", nil, nil, err)
	}
	receiving()
	addr := Addr{Hostname(), int(port)}
	v, err := request(wire.Listen, 2, nil, uint32(port))
	if err != nil {
		return nil, opError("listen", nil, addr, os.NewSyscallError("bind", err))
	}
	addr.Port = int(v[1])
	l := &Listener{handle: v[0], addr: addr, more: make(chan struct{})}
	table.Lock()
	defer table.Unlock()
	if table.listeners == nil {
		table.listeners = map[uint32]*Listener{}
	}
	table.listeners[l.handle] = l
	return l, nil
}

// accepted handles a new connection.
func accepted(h uint32, rest []byte) {
	v, peer, ok := wire.Cut(rest, 2)
	if !ok {
		panic("guest: malformed frame")
	}
	table.Lock()
	l := table.listeners[v[0]]
	table.Unlock()
	if l != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
	}
	if l == nil || l.closed {
		_, _ = request(wire.Close, 0, nil, h)
		return
	}
	l.queue = append(l.queue, register(h, &Conn{
		opened: true, local: l.addr, remote: Addr{string(peer), int(v[1])},
	}))
	l.change()
}

func (l *Listener) change() {
	close(l.more)
	l.more = make(chan struct{})
}

// Accept waits for the next connection.
func (l *Listener) Accept() (net.Conn, error) {
	for {
		l.mu.Lock()
		if l.closed {
			l.mu.Unlock()
			return nil, opError("accept", nil, l.addr, net.ErrClosed)
		}
		if len(l.queue) > 0 {
			c := l.queue[0]
			l.queue = l.queue[1:]
			l.mu.Unlock()
			return c, nil
		}
		more := l.more
		l.mu.Unlock()
		<-more
	}
}

// Close stops listening. Connections that nobody has accepted are closed.
func (l *Listener) Close() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return opError("close", nil, l.addr, net.ErrClosed)
	}
	l.closed = true
	table.Lock()
	delete(table.listeners, l.handle)
	table.Unlock()
	_, err := request(wire.Unlisten, 0, nil, l.handle)
	for _, c := range l.queue {
		_ = c.Close()
	}
	l.queue = nil
	l.change()
	return err
}

// Addr returns the address of the listener.
func (l *Listener) Addr() net.Addr { return l.addr }

// Conn is a connection to another node. It is a net.Conn.
type Conn struct {
	handle        uint32
	local, remote Addr

	mu      sync.Mutex
	changed chan struct{} // closed and replaced when something changes
	opened  bool
	closed  bool
	ended   bool   // nothing comes after unread
	unread  []byte // has arrived
	failure error  // why the connection is broken
	noWrite bool   // after CloseWrite

	writing     sync.Mutex // one Write at a time, or their data would mix
	read, write deadline
}

// Dial connects to a node, as net.Dial does.
func Dial(network, address string) (net.Conn, error) {
	return DialContext(context.Background(), network, address)
}

// DialTimeout is Dial with a limit on the time.
func DialTimeout(network, address string, timeout time.Duration) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return DialContext(ctx, network, address)
}

// DialContext is Dial until ctx is done. It fits the field of that name in http.Transport.
func DialContext(ctx context.Context, network, address string) (net.Conn, error) {
	if err := checkNetwork(network); err != nil {
		return nil, opError("dial", nil, nil, err)
	}
	host, port, err := splitAddr(address)
	if err != nil {
		return nil, opError("dial", nil, nil, err)
	}
	if err := ctx.Err(); err != nil {
		return nil, opError("dial", nil, nil, dialError(err))
	}
	receiving()
	c := &Conn{local: Addr{Host: Hostname()}, remote: Addr{host, int(port)}}
	// No frame about the connection can be handled before it is registered: the goroutine
	// that does that runs only when this one waits.
	v, err := request(wire.Dial, 2, []byte(host), uint32(port))
	switch {
	case errors.Is(err, syscall.Errno(wire.NoSuchHost)):
		return nil, opError("dial", nil, nil, &net.DNSError{Err: "no such host", Name: host, IsNotFound: true})
	case err != nil:
		return nil, opError("dial", nil, c.remote, os.NewSyscallError("connect", err))
	}
	c.local.Port = int(v[1])
	register(v[0], c)
	for {
		c.mu.Lock()
		opened, failure, changed := c.opened, c.failure, c.changed
		c.mu.Unlock()
		switch {
		case opened:
			return c, nil
		case failure != nil:
			_ = c.Close()
			return nil, opError("dial", nil, c.remote, os.NewSyscallError("connect", failure))
		}
		select {
		case <-changed:
		case <-ctx.Done():
			_ = c.Close()
			return nil, opError("dial", nil, c.remote, dialError(ctx.Err()))
		}
	}
}

// dialError makes the end of a context look as package net does it.
func dialError(err error) error {
	if errors.Is(err, context.DeadlineExceeded) {
		return os.ErrDeadlineExceeded
	}
	return err
}

// change wakes all goroutines that wait for the connection. c.mu is held.
func (c *Conn) change() {
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *Conn) error(op string, err error) error { return opError(op, c.local, c.remote, err) }

// Read reads what has arrived, or waits for it. The other side decides nothing about how much
// comes at once.
func (c *Conn) Read(p []byte) (int, error) {
	for {
		c.mu.Lock()
		switch {
		case c.closed:
			c.mu.Unlock()
			return 0, c.error("read", net.ErrClosed)
		case c.read.expired:
			c.mu.Unlock()
			return 0, c.error("read", os.ErrDeadlineExceeded)
		case len(p) == 0:
			c.mu.Unlock()
			return 0, nil
		case len(c.unread) > 0:
			n := copy(p, c.unread)
			c.unread = c.unread[n:]
			if c.failure == nil {
				// It fails if the connection has broken, and the frame that says so is
				// still in the inbox.
				_, _ = request(wire.Consumed, 0, nil, c.handle, uint32(n))
			}
			c.mu.Unlock()
			return n, nil
		case c.ended:
			c.mu.Unlock()
			return 0, io.EOF
		case c.failure != nil:
			err := c.failure
			c.mu.Unlock()
			return 0, c.error("read", os.NewSyscallError("read", err))
		}
		changed := c.changed
		c.mu.Unlock()
		<-changed
	}
}

// Write sends p. It returns when all of it is in the buffer of the connection, which does not
// mean that it has arrived.
func (c *Conn) Write(p []byte) (int, error) {
	c.writing.Lock()
	defer c.writing.Unlock()
	total := 0
	for {
		c.mu.Lock()
		var err error
		switch {
		case c.closed:
			err = net.ErrClosed
		case c.write.expired:
			err = os.ErrDeadlineExceeded
		case c.failure != nil:
			err = os.NewSyscallError("write", c.failure)
		case c.noWrite:
			err = os.NewSyscallError("write", syscall.EPIPE)
		}
		changed := c.changed
		if err == nil && total < len(p) {
			// An error means that the connection has broken, and that the frame that says
			// so is still in the inbox.
			if v, failed := request(wire.Write, 1, p[total:], c.handle); failed == nil {
				total += int(v[0])
			}
		}
		c.mu.Unlock()
		if err != nil {
			return total, c.error("write", err)
		}
		if total == len(p) {
			return total, nil
		}
		<-changed
	}
}

// CloseWrite tells the other side that nothing more comes. Reading goes on.
func (c *Conn) CloseWrite() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.closed:
		return c.error("close", net.ErrClosed)
	case c.failure != nil || c.noWrite:
		return c.error("close", os.NewSyscallError("shutdown", syscall.ENOTCONN))
	}
	c.noWrite = true
	c.change()
	_, _ = request(wire.CloseWrite, 0, nil, c.handle) // as in Read
	return nil
}

// Close ends the connection. What was written is still sent. If something was not read, the
// other side sees a reset.
func (c *Conn) Close() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return c.error("close", net.ErrClosed)
	}
	c.closed = true
	c.read.set(c, time.Time{})
	c.write.set(c, time.Time{})
	unregister(c.handle)
	if c.failure == nil {
		_, _ = request(wire.Close, 0, nil, c.handle) // as in Read
	}
	c.change()
	return nil
}

// LocalAddr returns the address of this side.
func (c *Conn) LocalAddr() net.Addr { return c.local }

// RemoteAddr returns the address of the other side.
func (c *Conn) RemoteAddr() net.Addr { return c.remote }

// SetDeadline sets both deadlines.
func (c *Conn) SetDeadline(t time.Time) error { return c.setDeadlines(t, &c.read, &c.write) }

// SetReadDeadline sets when Read gives up. Zero means never.
func (c *Conn) SetReadDeadline(t time.Time) error { return c.setDeadlines(t, &c.read) }

// SetWriteDeadline sets when Write gives up. Zero means never.
func (c *Conn) SetWriteDeadline(t time.Time) error { return c.setDeadlines(t, &c.write) }

func (c *Conn) setDeadlines(t time.Time, list ...*deadline) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return c.error("set", net.ErrClosed)
	}
	for _, d := range list {
		d.set(c, t)
	}
	c.change()
	return nil
}

// deadline is protected by the mutex of its connection.
type deadline struct {
	expired bool
	timer   *time.Timer
	version int // tells a timer that it is out of date
}

func (d *deadline) set(c *Conn, t time.Time) {
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
	d.version++
	left := time.Until(t)
	d.expired = !t.IsZero() && left <= 0
	if t.IsZero() || d.expired {
		return
	}
	version := d.version
	d.timer = time.AfterFunc(left, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if d.version == version {
			d.expired = true
			c.change()
		}
	})
}
