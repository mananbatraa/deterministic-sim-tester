package kv

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// open opens a store. Its log stays open until the test ends.
func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir, Options{})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func do(t *testing.T, s *Store, req Request, want bool) {
	t.Helper()
	if done, err := s.Do(req); err != nil || done != want {
		t.Errorf("%+v: %v, %v", req, done, err)
	}
}

func get(t *testing.T, s *Store, key, want string) {
	t.Helper()
	if got, ok := s.Get(key); got != want || ok != (want != "") {
		t.Errorf("%s = %q, %v, want %q", key, got, ok, want)
	}
}

func TestStoreAndReplay(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	do(t, s, Request{Client: "a", Seq: 1, Key: "x", Value: "1"}, true)
	do(t, s, Request{Client: "a", Seq: 2, Key: "x", Value: "2", CAS: true, Old: "0"}, false)
	do(t, s, Request{Client: "b", Seq: 7, Key: "x", Value: "3", CAS: true, Old: "1"}, true)
	do(t, s, Request{Client: "b", Seq: 7, Key: "x", Value: "3", CAS: true, Old: "1"}, true) // again
	do(t, s, Request{Client: "c", Seq: 1, Key: "y", Value: "4", CAS: true}, false)          // there is no y
	get(t, s, "x", "3")
	get(t, s, "y", "")

	again := open(t, dir)
	get(t, again, "x", "3")
	do(t, again, Request{Client: "a", Seq: 2, Key: "x", Value: "2", CAS: true, Old: "3"}, false) // as before
	if _, err := again.Do(Request{Client: "a", Seq: 1, Key: "x", Value: "1"}); !errors.Is(err, ErrStale) {
		t.Errorf("an old request gave %v", err)
	}
	get(t, again, "x", "3")
}

func TestReplayStopsAtDamage(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, logName)
	s := open(t, dir)
	do(t, s, Request{Client: "a", Seq: 1, Key: "x", Value: "1"}, true)
	first, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	do(t, s, Request{Client: "a", Seq: 2, Key: "x", Value: "2"}, true)
	both, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	flipped := append([]byte{}, both...)
	flipped[len(flipped)-3] ^= 1
	for what, data := range map[string][]byte{
		"cut header": both[:len(first)+5], "cut record": both[:len(both)-1], "wrong bit": flipped,
		"zeros": append(append([]byte{}, first...), make([]byte, 100)...), "huge": append(append([]byte{}, first...), strings.Repeat("\xff", 20)...),
	} {
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
		s := open(t, dir)
		get(t, s, "x", "1")
		if now, err := os.ReadFile(name); err != nil || string(now) != string(first) {
			t.Errorf("%s: the tail is still there: %d bytes, %v", what, len(now), err)
		}
		do(t, s, Request{Client: "a", Seq: 3, Key: "x", Value: "3"}, true)
		get(t, open(t, dir), "x", "3")
	}
}

func TestClientAndServer(t *testing.T) {
	srv := httptest.NewServer(Handler(open(t, t.TempDir())))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := func(name string) *Client {
		return &Client{HTTP: srv.Client(), Server: srv.URL, Name: name, Retry: time.Millisecond}
	}
	c := client("a & b")
	if v, ok, err := c.Get(ctx, "x"); v == "" || ok || err != nil {
		t.Errorf("no key: %q, %v, %v", v, ok, err)
	}
	long := strings.Repeat("long ", 10_000)
	if err := c.Put(ctx, "x y", long); err != nil {
		t.Error(err)
	}
	if ok, err := c.CAS(ctx, "x y", "other", "no"); ok || err != nil {
		t.Errorf("wrong old value: %v, %v", ok, err)
	}
	if v, ok, err := c.Get(ctx, "x y"); v != long || !ok || err != nil {
		t.Errorf("got %d bytes, %v, %v", len(v), ok, err)
	}

	// Ten clients count to 100 together.
	if err := c.Put(ctx, "n", ""); err != nil {
		t.Error(err)
	}
	var wg sync.WaitGroup
	for i := range 10 {
		wg.Go(func() {
			c := client(string(rune('A' + i)))
			for done := 0; done < 10; {
				old, _, err := c.Get(ctx, "n")
				if err != nil {
					t.Error(err)
					return
				}
				ok, err := c.CAS(ctx, "n", old, old+"I")
				if err != nil {
					t.Error(err)
					return
				}
				if ok {
					done++
				}
			}
		})
	}
	wg.Wait()
	if v, _, err := c.Get(ctx, "n"); len(v) != 100 || err != nil {
		t.Errorf("counted to %d, %v", len(v), err)
	}
}

func TestHandlerRefuses(t *testing.T) {
	h := Handler(open(t, t.TempDir()))
	for _, tt := range []struct {
		method, path string
		status       int
	}{
		{"PUT", "/kv/x", 400}, {"PUT", "/kv/x?client=a", 400}, {"PUT", "/kv/x?seq=1", 400},
		{"PUT", "/kv/x?client=a&seq=2", 204}, {"PUT", "/kv/x?client=a&seq=1", 409}, {"PUT", "/kv/x?client=b&seq=1&old=z", 412},
		{"POST", "/kv/x", 405}, {"GET", "/other", 404},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(tt.method, tt.path, strings.NewReader("v")))
		if w.Code != tt.status {
			t.Errorf("%s %s = %d, want %d", tt.method, tt.path, w.Code, tt.status)
		}
	}
}

func TestClientGivesUp(t *testing.T) {
	var calls atomic.Int32 // the last call can still be running when the client has given up
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	c := &Client{HTTP: srv.Client(), Server: srv.URL, Name: "a", Retry: time.Millisecond}
	if err := c.Put(ctx, "x", "1"); err == nil || calls.Load() < 2 {
		t.Errorf("%v after %d calls", err, calls.Load())
	}
}
