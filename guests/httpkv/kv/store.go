// Package kv is a small key-value server with an HTTP interface and a write-ahead log, and a
// client for it. It is an ordinary Go package: it uses net/http, package os, goroutines and
// timers, and knows nothing of the simulator. The program around it runs it inside of one.
//
// The server promises that its answers are linearizable, that what it has confirmed
// survives a power failure, and that a request that a client sends again is carried out once.
package kv

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Planted mistakes, by name. An empty name is the correct version.
const (
	// AckEarly answers before the log is synced.
	AckEarly = "ack-early"
	// DirtyRead shows a value that is not synced yet.
	DirtyRead = "dirty-read"
	// NoDirSync does not sync the directory after creating the log.
	NoDirSync = "no-dir-sync"
	// KeepTail leaves the torn record at the end of the log after a crash, and appends
	// after it.
	KeepTail = "keep-tail"
	// TrustCache takes what it finds in the log at the start for durable, although
	// the process may have died before the sync while the machine went on.
	TrustCache = "trust-cache"
	// NoDedup carries out a request again when it arrives again.
	NoDedup = "no-dedup"
	// OneRead takes what one Read returns for the whole body of a request.
	OneRead = "one-read"
)

// ErrStale means that the client has sent a later request since.
var ErrStale = errors.New("kv: the request is out of date")

// How long the log waits for more records before it writes, and before it syncs. A sync is
// expensive, so many writes share one.
const (
	writeDelay = 2 * time.Millisecond
	syncDelay  = 40 * time.Millisecond
)

const (
	logName    = "log"
	headerSize = 8
	maxRecord  = 1 << 20
)

// Request changes the store.
type Request struct {
	// Client and Seq identify the request. The numbers of a client go up.
	Client string
	Seq    uint64
	// Key and Value are what to store.
	Key, Value string
	// CAS makes the change only if the key has the value Old.
	CAS bool
	Old string
}

// record is an entry of the log.
type record struct {
	Request
	// Done is what the client is told: whether the change was made.
	Done bool
}

// Options change how a [Store] works. The zero value is right for real use.
type Options struct {
	// Bug names a planted mistake.
	Bug string
	// Rare is asked at places where something unusual but correct can happen. A test
	// makes it say yes now and then.
	Rare func(place string) bool
}

// Store keeps the data in memory and in a log.
type Store struct {
	bug  string
	rare func(place string) bool
	log  *os.File

	mu       sync.Mutex
	changed  *sync.Cond // durable has gone up, or there is something to write
	values   map[string]string
	sessions map[string]record // the latest request of each client
	pending  []byte            // records that are not in the log yet
	latest   uint64            // number of the latest record
	durable  uint64            // number of the latest record that is synced
}

// Open reads the log in dir, or creates it.
func Open(dir string, o Options) (*Store, error) {
	if o.Rare == nil {
		o.Rare = func(string) bool { return false }
	}
	s := &Store{bug: o.Bug, rare: o.Rare, values: map[string]string{}, sessions: map[string]record{}}
	s.changed = sync.NewCond(&s.mu)
	name := filepath.Join(dir, logName)
	data, err := os.ReadFile(name)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("kv: %w", err)
	}
	good := s.replay(data)
	if s.log, err = os.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600); err != nil {
		return nil, fmt.Errorf("kv: %w", err)
	}
	if good < len(data) && s.bug != KeepTail {
		if err := s.log.Truncate(int64(good)); err != nil {
			return nil, fmt.Errorf("kv: %w", err)
		}
	}
	if s.bug != TrustCache {
		if err := s.log.Sync(); err != nil {
			return nil, fmt.Errorf("kv: %w", err)
		}
	}
	if s.bug != NoDirSync {
		if err := syncDir(dir); err != nil {
			return nil, fmt.Errorf("kv: %w", err)
		}
	}
	go s.commit()
	return s, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// replay carries out the records in data and returns where the last good one ends.
func (s *Store) replay(data []byte) int {
	at := 0
	for {
		rest := data[at:]
		if len(rest) < headerSize {
			return at
		}
		n := int(binary.LittleEndian.Uint32(rest))
		// A crash can leave zeros, and the checksum of nothing is zero.
		if n == 0 || n > maxRecord || n > len(rest)-headerSize {
			return at
		}
		payload := rest[headerSize : headerSize+n]
		var r record
		if crc32.ChecksumIEEE(payload) != binary.LittleEndian.Uint32(rest[4:]) || json.Unmarshal(payload, &r) != nil {
			return at
		}
		s.apply(r)
		at += headerSize + n
	}
}

func (s *Store) apply(r record) {
	if r.Done {
		s.values[r.Key] = r.Value
	}
	s.sessions[r.Client] = r
}

// commit writes and syncs records in groups, for as long as the process lives. If that
// fails, nobody knows what is in the log, so the process must not go on.
func (s *Store) commit() {
	for {
		s.mu.Lock()
		for len(s.pending) == 0 {
			s.changed.Wait()
		}
		s.mu.Unlock()
		s.pause("kv: slow to write", writeDelay)
		s.mu.Lock()
		data, upTo := s.pending, s.latest
		s.pending = nil
		s.mu.Unlock()
		if _, err := s.log.Write(data); err != nil {
			panic(fmt.Errorf("kv: %w", err))
		}
		s.pause("kv: slow to sync", syncDelay)
		if err := s.log.Sync(); err != nil {
			panic(fmt.Errorf("kv: %w", err))
		}
		s.mu.Lock()
		s.durable = upTo
		s.changed.Broadcast()
		s.mu.Unlock()
	}
}

// pause waits for more records, or for much longer, as on a machine that is busy.
func (s *Store) pause(place string, d time.Duration) {
	if s.rare(place) {
		d *= 5
	}
	time.Sleep(d)
}

// wait returns when all records up to n are durable. s.mu is held.
func (s *Store) wait(n uint64) {
	for s.durable < n {
		s.changed.Wait()
	}
}

// Get returns the value of a key.
func (s *Store) Get(key string) (value string, ok bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	value, ok = s.values[key]
	if s.bug != DirtyRead {
		s.wait(s.latest) // a crash must not take back what somebody has seen
	}
	return value, ok
}

// Do carries out a request, unless it was done before, and reports whether the change was
// made.
func (s *Store) Do(req Request) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	last, known := s.sessions[req.Client]
	if s.bug == NoDedup {
		known = false
	}
	switch {
	case known && req.Seq < last.Seq:
		return false, ErrStale
	case !known || req.Seq > last.Seq:
		last = record{Request: req, Done: true}
		if current, ok := s.values[req.Key]; req.CAS {
			last.Done = ok && current == req.Old
		}
		payload, err := json.Marshal(last)
		if err != nil {
			return false, fmt.Errorf("kv: %w", err)
		}
		s.apply(last)
		s.latest++
		s.pending = binary.LittleEndian.AppendUint32(s.pending, uint32(len(payload)))
		s.pending = binary.LittleEndian.AppendUint32(s.pending, crc32.ChecksumIEEE(payload))
		s.pending = append(s.pending, payload...)
		s.changed.Broadcast()
	}
	if s.bug != AckEarly {
		s.wait(s.latest)
	}
	return last.Done, nil
}
