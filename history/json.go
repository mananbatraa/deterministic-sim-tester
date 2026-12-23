package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"
)

// The JSON form of a history is an array of operations that people can read:
// durations are strings such as "1.5s" and fields that are not set are left out.

type duration time.Duration

func (d duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

func (d *duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(string(text))
	*d = duration(v)
	return err
}

type momentJSON struct {
	Pos int      `json:"pos"`
	At  duration `json:"at"`
}

type replyJSON struct {
	Value string `json:"value,omitempty"`
	OK    bool   `json:"ok,omitempty"`
}

type opJSON struct {
	ID      int         `json:"id"`
	Client  int         `json:"client"`
	Process int         `json:"process"`
	Do      Action      `json:"do"`
	Key     string      `json:"key,omitempty"`
	Old     string      `json:"old,omitempty"`
	Value   string      `json:"value,omitempty"`
	Outcome Outcome     `json:"outcome"`
	Reply   *replyJSON  `json:"reply,omitempty"`
	Note    string      `json:"note,omitempty"`
	Invoke  momentJSON  `json:"invoke"`
	Return  *momentJSON `json:"return,omitempty"`
}

// MarshalJSON implements json.Marshaler. It refuses a history that is not
// valid, because that could not be read back.
func (h History) MarshalJSON() ([]byte, error) {
	if err := h.Validate(); err != nil {
		return nil, err
	}
	out := make([]opJSON, len(h))
	for i := range h {
		o := &h[i]
		out[i] = opJSON{
			ID: o.ID, Client: o.Client, Process: o.Process,
			Do: o.Call.Do, Key: o.Call.Key, Old: o.Call.Old, Value: o.Call.Value,
			Outcome: o.Outcome, Note: o.Note,
			Invoke: momentJSON{o.Invoke.Pos, duration(o.Invoke.At)},
		}
		if o.Reply != (Reply{}) {
			out[i].Reply = &replyJSON{o.Reply.Value, o.Reply.OK}
		}
		if !o.Pending() {
			out[i].Return = &momentJSON{o.Return.Pos, duration(o.Return.At)}
		}
	}
	return json.Marshal(out)
}

// UnmarshalJSON implements json.Unmarshaler. It accepts only valid histories
// (see [History.Validate]) and no unknown fields.
func (h *History) UnmarshalJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var in []opJSON
	if err := dec.Decode(&in); err != nil {
		return fmt.Errorf("history: decode: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("history: decode: data after the history")
	}
	out := make(History, len(in))
	for i := range in {
		j := &in[i]
		out[i] = Op{
			ID: j.ID, Client: j.Client, Process: j.Process,
			Call:    Call{Do: j.Do, Key: j.Key, Old: j.Old, Value: j.Value},
			Outcome: j.Outcome, Note: j.Note,
			Invoke: Moment{j.Invoke.Pos, time.Duration(j.Invoke.At)},
		}
		if j.Reply != nil {
			out[i].Reply = Reply{j.Reply.Value, j.Reply.OK}
		}
		if j.Return != nil {
			if j.Return.Pos == 0 {
				return fmt.Errorf("%w: operation %d: its return has no position", ErrInvalid, i)
			}
			out[i].Return = Moment{j.Return.Pos, time.Duration(j.Return.At)}
		}
	}
	if err := out.Validate(); err != nil {
		return err
	}
	*h = out
	return nil
}
