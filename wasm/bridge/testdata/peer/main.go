//go:build wasip1

// Command peer has the programs for the tests of package bridge.
package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/guest"
	"github.com/mananbatraa/deterministic-sim-tester/history"
)

func main() {
	log.SetFlags(0)
	programs[os.Args[1]]()
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

var programs = map[string]func(){
	"echo": func() { // sends back what it gets
		l := must(guest.Listen("tcp", ":7"))
		for {
			c := must(l.Accept())
			go func() {
				defer func() { _ = c.Close() }()
				_, _ = io.Copy(c, c)
			}()
		}
	},
	"stream":  stream,
	"errors":  errorsOf,
	"silent":  func() { must(guest.Listen("tcp", ":7")); select {} },
	"web":     web,
	"fetch":   fetch,
	"client":  client,
	"nothing": func() { time.Sleep(time.Hour) },
	"no-net":  func() { must(guest.Listen("tcp", ":7")) },
	"leaks":   leaks,
	"tidy": func() { // leaves with data that is still under way
		c := must(guest.Dial("tcp", "server:7"))
		must(c.Write(bytes.Repeat([]byte("x"), 50_000)))
	},
	"count": func() {
		l := must(guest.Listen("tcp", ":7"))
		c := must(l.Accept())
		b, err := io.ReadAll(c)
		fmt.Println(len(b), err)
	},
}

// stream sends random data to an echo server and compares what comes back, on
// one connection after the other, whatever goes wrong with them.
func stream() {
	done := 0
	for attempt := 0; done < 3; attempt++ {
		c, err := guest.DialTimeout("tcp", "server:7", 5*time.Second)
		if err != nil {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		data := make([]byte, 1+rand.IntN(200_000))
		for i := range data {
			data[i] = byte(rand.Uint32())
		}
		go func() {
			for rest := data; len(rest) > 0; {
				n := min(1+rand.IntN(50_000), len(rest))
				if _, err := c.Write(rest[:n]); err != nil {
					return
				}
				rest = rest[n:]
			}
			_ = c.(*guest.Conn).CloseWrite()
		}()
		_ = c.SetReadDeadline(time.Now().Add(time.Minute))
		got, err := io.ReadAll(c)
		if !bytes.HasPrefix(data, got) {
			guest.Failf("the echo of %d bytes is wrong", len(data))
		}
		if err == nil {
			if len(got) != len(data) {
				guest.Failf("the echo ended after %d of %d bytes", len(got), len(data))
			}
			done++
		}
		_ = c.Close()
	}
	fmt.Println("done")
}

// leaks talks to itself and gives up on connections at awkward moments. The other end must
// hear of it every time.
func leaks() {
	ends := func(what string, c net.Conn) {
		_ = c.SetReadDeadline(time.Now().Add(time.Second))
		_, err := c.Read(make([]byte, 1))
		fmt.Println(what, errors.Is(err, io.EOF) || errors.Is(err, syscall.ECONNRESET))
	}
	l := must(guest.Listen("tcp", ":7"))
	c := must(guest.Dial("tcp", "localhost:7"))
	time.Sleep(10 * time.Millisecond)
	must(0, l.Close())
	ends("nobody accepted it", c)

	// The connection is made while the sync holds up the program, so the listener hears of
	// it only after it was closed.
	f := must(os.Create("/data/file"))
	l = must(guest.Listen("tcp", ":7"))
	dialed := make(chan net.Conn)
	go func() { dialed <- must(guest.Dial("tcp", "localhost:7")) }()
	time.Sleep(10 * time.Microsecond)
	must(0, f.Sync())
	must(0, l.Close())
	ends("the listener was gone", <-dialed)

	// The dialer leaves in the middle of the handshake.
	l = must(guest.Listen("tcp", ":7"))
	_, err := guest.DialTimeout("tcp", "localhost:7", 30*time.Microsecond)
	fmt.Println("gave up", errors.Is(err, os.ErrDeadlineExceeded))
	time.AfterFunc(time.Second, func() { _ = l.Close() })
	_, err = l.Accept()
	fmt.Println("nobody came", errors.Is(err, net.ErrClosed))
}

func errorsOf() {
	say := func(what string, err error) {
		var ne net.Error
		var dns *net.DNSError
		fmt.Printf("%s: %v | refused=%v reset=%v timeout=%v deadline=%v closed=%v nohost=%v\n", what, err,
			errors.Is(err, syscall.ECONNREFUSED), errors.Is(err, syscall.ECONNRESET), errors.As(err, &ne) && ne.Timeout(),
			errors.Is(err, os.ErrDeadlineExceeded), errors.Is(err, net.ErrClosed), errors.As(err, &dns))
	}
	_, err := guest.Dial("tcp", "server:8")
	say("nobody listens", err)
	_, err = guest.Dial("tcp", "nowhere:8")
	say("no host", err)
	_, err = guest.Dial("udp", "server:8")
	say("network", err)
	_, err = guest.Dial("tcp", "server")
	say("no port", err)
	_, err = guest.Dial("tcp", "server:70000")
	say("bad port", err)
	l := must(guest.Listen("tcp", ":0"))
	_, err = guest.Listen("tcp", l.Addr().String())
	say("in use", err)
	_, err = guest.Listen("udp", ":0")
	say("listen udp", err)
	_ = l.Close()
	_, err = l.Accept()
	say("closed listener", err)
	say("close again", l.Close())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = guest.DialContext(ctx, "tcp", "server:7")
	say("canceled", err)
	start := time.Now()
	_, err = guest.DialTimeout("tcp", "down:7", 300*time.Millisecond)
	say("host is down", err)
	fmt.Println("after", time.Since(start))
	c := must(guest.Dial("tcp", "server:7"))
	fmt.Println(c.RemoteAddr(), c.RemoteAddr().Network(), strings.HasPrefix(c.LocalAddr().String(), "client:"), guest.Hostname())
	must(c.Write([]byte("x")))
	time.Sleep(time.Second)
	_ = c.SetReadDeadline(time.Now().Add(100 * time.Millisecond))
	_, err = c.Read(nil)
	say("empty read", err)
	must(c.Read(make([]byte, 1)))
	_, err = c.Read(make([]byte, 1))
	say("read deadline", err)
	_ = c.SetReadDeadline(time.Time{})
	half := c.(*guest.Conn)
	say("half close", half.CloseWrite())
	say("half close again", half.CloseWrite())
	_, err = c.Write([]byte("x"))
	say("write after half close", err)
	_, err = c.Read(make([]byte, 1))
	fmt.Println("end", err)
	say("close", c.Close())
	say("close again", c.Close())
	say("set", c.SetDeadline(time.Now()))
	_, err = c.Write(nil)
	say("write", err)

	silent := must(guest.Dial("tcp", "silent:7"))
	_ = silent.SetWriteDeadline(time.Now().Add(time.Second))
	n, err := silent.Write(make([]byte, 1<<20))
	say("write deadline", err)
	fmt.Println("buffered", n)
}

func web() {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /upper", func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return
		}
		time.Sleep(time.Duration(rand.IntN(20)) * time.Millisecond)
		_, _ = w.Write(bytes.ToUpper(b))
	})
	mux.HandleFunc("GET /slow", func(_ http.ResponseWriter, r *http.Request) {
		<-r.Context().Done() // when the client has gone
		fmt.Println("the client left:", r.Context().Err())
	})
	panic(http.Serve(must(guest.Listen("tcp", ":80")), mux))
}

func fetch() {
	hc := &http.Client{Transport: &http.Transport{DialContext: guest.DialContext, MaxIdleConnsPerHost: 2}, Timeout: 3 * time.Second}
	for i := 0; i < 20; {
		body := strings.Repeat(fmt.Sprintf("request %d ", i), 1+rand.IntN(2000))
		resp, err := hc.Post("http://server/upper", "text/plain", strings.NewReader(body))
		if err != nil {
			continue
		}
		b, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			continue
		}
		if resp.StatusCode != http.StatusOK || string(b) != strings.ToUpper(body) {
			guest.Failf("%s with %d bytes for %d", resp.Status, len(b), len(body))
		}
		i++
	}
	hc.Timeout = 100 * time.Millisecond
	_, err := hc.Get("http://server/slow")
	fmt.Println("done", os.IsTimeout(err))
}

func client() {
	for i := 0; ; i++ {
		guest.Pause(100 * time.Millisecond)
		op, turn := guest.Begin(history.Call{Do: history.Write, Key: "k", Value: fmt.Sprint(i)})
		switch turn {
		case guest.Stop:
			return
		case guest.Skip:
			continue
		}
		time.Sleep(10 * time.Millisecond)
		switch i % 3 {
		case 0:
			op.OK(history.Reply{OK: true, Value: "v"})
		case 1:
			op.Fail("no")
		case 2:
			op.Info("who knows")
		}
	}
}
