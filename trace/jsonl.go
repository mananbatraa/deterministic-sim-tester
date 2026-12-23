package trace

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"
)

// The file form of a trace is JSON Lines: a header, then one event per line.
// It is made for tools. Times are nanoseconds, digests are hexadecimal strings
// because they do not fit in a float, and fields that are not set are left out.
const (
	jsonFormat  = "dst-trace"
	jsonVersion = 1
)

type headerJSON struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
}

type eventJSON struct {
	Seq     uint64 `json:"seq"`
	At      int64  `json:"at"`
	Kind    Kind   `json:"kind"`
	Node    *int   `json:"node,omitempty"`
	Peer    *int   `json:"peer,omitempty"`
	Lamport uint64 `json:"lamport,omitempty"`
	Ref     uint64 `json:"ref,omitempty"`
	Name    string `json:"name,omitempty"`
	Digest  string `json:"digest,omitempty"`
	Detail  string `json:"detail,omitempty"`
	// Text that is not valid UTF-8 goes here instead, as base64.
	RawName   []byte `json:"rawName,omitempty"`
	RawDetail []byte `json:"rawDetail,omitempty"`
}

// ParseKind returns the kind with the given name.
func ParseKind(name string) (Kind, error) {
	if i := slices.Index(kindNames[:], name); i > 0 {
		return Kind(i), nil
	}
	return 0, fmt.Errorf("trace: unknown kind %q", name)
}

// MarshalText implements encoding.TextMarshaler.
func (k Kind) MarshalText() ([]byte, error) {
	if _, err := ParseKind(k.String()); err != nil {
		return nil, err
	}
	return []byte(k.String()), nil
}

// UnmarshalText implements encoding.TextUnmarshaler.
func (k *Kind) UnmarshalText(text []byte) error {
	v, err := ParseKind(string(text))
	if err != nil {
		return err
	}
	*k = v
	return nil
}

// Writer is a [Sink] that writes a trace as JSON Lines. A sink cannot return an
// error, so Writer keeps the first one for [Writer.Flush].
type Writer struct {
	buf *bufio.Writer
	enc *json.Encoder
	err error
}

// NewWriter returns a Writer that writes to w. Call Flush at the end.
func NewWriter(w io.Writer) *Writer {
	buf := bufio.NewWriterSize(w, 1<<16)
	enc := json.NewEncoder(buf)
	enc.SetEscapeHTML(false)
	return &Writer{buf: buf, enc: enc, err: enc.Encode(headerJSON{jsonFormat, jsonVersion})}
}

// Emit writes e.
func (w *Writer) Emit(e Event) {
	if w.err != nil {
		return
	}
	out := eventJSON{Seq: e.Seq, At: int64(e.At), Kind: e.Kind, Lamport: e.Lamport, Ref: e.Ref}
	if e.Node != NoNode {
		out.Node = &e.Node
	}
	if e.Peer != NoNode {
		out.Peer = &e.Peer
	}
	if e.Digest != 0 {
		out.Digest = fmt.Sprintf("%016x", e.Digest)
	}
	if utf8.ValidString(e.Name) {
		out.Name = e.Name
	} else {
		out.RawName = []byte(e.Name)
	}
	if utf8.ValidString(e.Detail) {
		out.Detail = e.Detail
	} else {
		out.RawDetail = []byte(e.Detail)
	}
	w.err = w.enc.Encode(out)
}

// Flush writes what is buffered and returns the first error of all writes.
func (w *Writer) Flush() error {
	if w.err == nil {
		w.err = w.buf.Flush()
	}
	if w.err != nil {
		return fmt.Errorf("trace: write: %w", w.err)
	}
	return nil
}

// Read reads a trace that a [Writer] has written. The events are exactly those
// that were emitted. It refuses a trace with gaps, unknown fields or unknown
// kinds.
func Read(r io.Reader) ([]Event, error) {
	dec := json.NewDecoder(r)
	dec.DisallowUnknownFields()
	var h headerJSON
	if err := dec.Decode(&h); err != nil {
		return nil, fmt.Errorf("trace: read header: %w", err)
	}
	if h.Format != jsonFormat || h.Version != jsonVersion {
		return nil, fmt.Errorf("trace: format %q version %d, want %q version %d", h.Format, h.Version, jsonFormat, jsonVersion)
	}
	var events []Event
	for {
		var in eventJSON
		err := dec.Decode(&in)
		if errors.Is(err, io.EOF) {
			return events, nil
		}
		var e Event
		if err == nil {
			e, err = in.event()
		}
		if n := len(events); err == nil && n > 0 && e.Seq != events[n-1].Seq+1 {
			err = fmt.Errorf("number %d follows %d", e.Seq, events[n-1].Seq)
		}
		if err != nil {
			return nil, fmt.Errorf("trace: read event %d: %w", len(events)+1, err)
		}
		events = append(events, e)
	}
}

func (j *eventJSON) event() (Event, error) {
	e := Event{
		Seq: j.Seq, At: time.Duration(j.At), Kind: j.Kind, Node: NoNode, Peer: NoNode,
		Lamport: j.Lamport, Ref: j.Ref, Name: j.Name, Detail: j.Detail,
	}
	if j.Kind == 0 {
		return e, errors.New("it has no kind")
	}
	if j.Node != nil {
		e.Node = *j.Node
	}
	if j.Peer != nil {
		e.Peer = *j.Peer
	}
	if len(j.RawName) > 0 {
		e.Name = string(j.RawName)
	}
	if len(j.RawDetail) > 0 {
		e.Detail = string(j.RawDetail)
	}
	if j.Digest != "" {
		d, err := strconv.ParseUint(j.Digest, 16, 64)
		if err != nil {
			return e, fmt.Errorf("digest: %w", err)
		}
		e.Digest = d
	}
	return e, nil
}
