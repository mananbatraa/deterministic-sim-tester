package kv

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Handler returns the HTTP interface of a store:
//
//	GET /kv/KEY                             200 and the value, or 404
//	PUT /kv/KEY?client=C&seq=N              204; the body is the value
//	PUT /kv/KEY?client=C&seq=N&old=VALUE    204, or 412 if the value is another
//
// A request that is older than another one of the client gets 409.
func Handler(s *Store) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /kv/{key}", func(w http.ResponseWriter, r *http.Request) {
		value, ok := s.Get(r.PathValue("key"))
		if !ok {
			http.Error(w, "no such key", http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, value) // the client notices if it gets less
	})
	mux.HandleFunc("PUT /kv/{key}", func(w http.ResponseWriter, r *http.Request) {
		value, err := body(r, s.bug)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		q := r.URL.Query()
		seq, err := strconv.ParseUint(q.Get("seq"), 10, 64)
		if err != nil || q.Get("client") == "" {
			http.Error(w, "client and seq are needed", http.StatusBadRequest)
			return
		}
		done, err := s.Do(Request{
			Client: q.Get("client"), Seq: seq, Key: r.PathValue("key"), Value: value, CAS: q.Has("old"), Old: q.Get("old"),
		})
		switch {
		case errors.Is(err, ErrStale):
			http.Error(w, err.Error(), http.StatusConflict)
		case err != nil:
			http.Error(w, err.Error(), http.StatusInternalServerError)
		case !done:
			w.WriteHeader(http.StatusPreconditionFailed)
		default:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	return mux
}

func body(r *http.Request, bug string) (string, error) {
	limited := io.LimitReader(r.Body, maxRecord/2)
	if bug == OneRead {
		buf := make([]byte, maxRecord/2)
		n, err := limited.Read(buf)
		if errors.Is(err, io.EOF) {
			err = nil
		}
		return string(buf[:n]), err
	}
	b, err := io.ReadAll(limited)
	return string(b), err
}

// Client sends requests until they are answered.
type Client struct {
	// HTTP does the requests. Its Timeout is that of one attempt.
	HTTP *http.Client
	// Server is the address of the server, such as "http://kv:80".
	Server string
	// Name identifies the client. No two may share it.
	Name string
	// Retry is the pause between two attempts.
	Retry time.Duration

	seq uint64
}

// Get returns the value of a key.
func (c *Client) Get(ctx context.Context, key string) (value string, ok bool, err error) {
	status, value, err := c.do(ctx, http.MethodGet, "/kv/"+url.PathEscape(key), "")
	return value, status == http.StatusOK, err
}

// Put stores a value.
func (c *Client) Put(ctx context.Context, key, value string) error {
	c.seq++
	_, _, err := c.do(ctx, http.MethodPut, c.path(key), value)
	return err
}

// CAS stores a value if the current one is old, and reports whether it was.
func (c *Client) CAS(ctx context.Context, key, old, value string) (bool, error) {
	c.seq++
	status, _, err := c.do(ctx, http.MethodPut, c.path(key)+"&old="+url.QueryEscape(old), value)
	return status == http.StatusNoContent, err
}

func (c *Client) path(key string) string {
	return fmt.Sprintf("/kv/%s?client=%s&seq=%d", url.PathEscape(key), url.QueryEscape(c.Name), c.seq)
}

// do tries until there is an answer or ctx is done. An error means that nobody knows whether
// the request was carried out.
func (c *Client) do(ctx context.Context, method, path, value string) (int, string, error) {
	for {
		status, answer, err := c.try(ctx, method, path, value)
		switch {
		case err == nil && status < 500 && status != http.StatusBadRequest && status != http.StatusConflict:
			return status, answer, nil
		case err == nil:
			err = fmt.Errorf("kv: status %d: %s", status, answer)
		}
		select {
		case <-ctx.Done():
			return 0, "", err
		case <-time.After(c.Retry):
		}
	}
}

func (c *Client) try(ctx context.Context, method, path, value string) (int, string, error) {
	req, err := http.NewRequestWithContext(ctx, method, c.Server+path, strings.NewReader(value))
	if err != nil {
		return 0, "", fmt.Errorf("kv: %w", err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, "", fmt.Errorf("kv: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, "", fmt.Errorf("kv: %w", err)
	}
	return resp.StatusCode, string(answer), nil
}
