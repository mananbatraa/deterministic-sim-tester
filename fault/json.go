package fault

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/mananbatraa/deterministic-sim-tester/sim"
	"github.com/mananbatraa/deterministic-sim-tester/sim/clock"
	"github.com/mananbatraa/deterministic-sim-tester/sim/disk"
	"github.com/mananbatraa/deterministic-sim-tester/sim/net"
)

// The JSON form of a plan is meant to be read and edited by people: durations
// are strings such as "1.5s", links are strings such as "n0>n1", and fields
// that are not set are left out. These types mirror the real ones. Floats are
// written with as many digits as it takes to read back the same bits.

type duration time.Duration

func (d duration) MarshalText() ([]byte, error) { return []byte(time.Duration(d).String()), nil }

func (d *duration) UnmarshalText(text []byte) error {
	v, err := time.ParseDuration(string(text))
	*d = duration(v)
	return err
}

type planJSON struct {
	Heal    duration     `json:"heal,omitzero"`
	Buggify *buggifyJSON `json:"buggify,omitempty"`
	Faults  []faultJSON  `json:"faults"`
}

type buggifyJSON struct {
	Activate float64  `json:"activate,omitzero"`
	Fire     float64  `json:"fire,omitzero"`
	Only     []string `json:"only,omitempty"`
}

type faultJSON struct {
	At    duration     `json:"at"`
	For   duration     `json:"for,omitzero"`
	Crash []sim.NodeID `json:"crash,omitempty"`
	Kill  []sim.NodeID `json:"kill,omitempty"`
	Stop  []sim.NodeID `json:"stop,omitempty"`
	Pause []sim.NodeID `json:"pause,omitempty"`
	Net   *netJSON     `json:"net,omitempty"`
	Clock *clockJSON   `json:"clock,omitempty"`
	Disk  *diskJSON    `json:"disk,omitempty"`
	Flip  *flipJSON    `json:"flip,omitempty"`
}

type netJSON struct {
	Name          string     `json:"name,omitempty"`
	Links         []net.Link `json:"links,omitempty"`
	Everywhere    bool       `json:"everywhere,omitempty"`
	Block         bool       `json:"block,omitempty"`
	SpareInFlight bool       `json:"spareInFlight,omitempty"`
	Delay         duration   `json:"delay,omitzero"`
	Jitter        duration   `json:"jitter,omitzero"`
	Loss          float64    `json:"loss,omitzero"`
	Duplicate     float64    `json:"duplicate,omitzero"`
	Reorder       float64    `json:"reorder,omitzero"`
	ReorderDelay  duration   `json:"reorderDelay,omitzero"`
	Bandwidth     int64      `json:"bandwidth,omitzero"`
}

type clockJSON struct {
	Name       string       `json:"name,omitempty"`
	Nodes      []sim.NodeID `json:"nodes,omitempty"`
	Everywhere bool         `json:"everywhere,omitempty"`
	Jump       duration     `json:"jump,omitzero"`
	Drift      clock.PPB    `json:"driftPPB,omitzero"`
}

type diskJSON struct {
	Name       string       `json:"name,omitempty"`
	Nodes      []sim.NodeID `json:"nodes,omitempty"`
	Everywhere bool         `json:"everywhere,omitempty"`
	Full       bool         `json:"full,omitempty"`
	WriteError float64      `json:"writeError,omitzero"`
	ReadError  float64      `json:"readError,omitzero"`
	SyncError  float64      `json:"syncError,omitzero"`
	IgnoreSync float64      `json:"ignoreSync,omitzero"`
	Corrupt    float64      `json:"corrupt,omitzero"`
	Delay      duration     `json:"delay,omitzero"`
	Bandwidth  int64        `json:"bandwidth,omitzero"`
}

type flipJSON struct {
	Node sim.NodeID `json:"node"`
	File string     `json:"file,omitempty"`
	Bits int        `json:"bits"`
}

// MarshalJSON implements json.Marshaler. json.Marshal writes the ">" of a link
// as \u003e, which reads back the same; for files that people look at, use a
// json.Encoder with SetEscapeHTML(false).
func (p Plan) MarshalJSON() ([]byte, error) {
	out := planJSON{Heal: duration(p.Heal), Buggify: (*buggifyJSON)(p.Buggify), Faults: make([]faultJSON, len(p.Faults))}
	for i, f := range p.Faults {
		j := faultJSON{
			At: duration(f.At), For: duration(f.For),
			Crash: f.Crash, Kill: f.Kill, Stop: f.Stop, Pause: f.Pause, Flip: (*flipJSON)(f.Flip),
		}
		if n := f.Net; n != nil {
			j.Net = &netJSON{
				Name: n.Name, Links: n.Links, Everywhere: n.Everywhere,
				Block: n.Block, SpareInFlight: n.SpareInFlight,
				Delay: duration(n.Delay), Jitter: duration(n.Jitter),
				Loss: n.Loss, Duplicate: n.Duplicate, Reorder: n.Reorder,
				ReorderDelay: duration(n.ReorderDelay), Bandwidth: n.Bandwidth,
			}
		}
		if c := f.Clock; c != nil {
			j.Clock = &clockJSON{Name: c.Name, Nodes: c.Nodes, Everywhere: c.Everywhere, Jump: duration(c.Jump), Drift: c.Drift}
		}
		if d := f.Disk; d != nil {
			j.Disk = &diskJSON{
				Name: d.Name, Nodes: d.Nodes, Everywhere: d.Everywhere, Full: d.Full,
				WriteError: d.WriteError, ReadError: d.ReadError, SyncError: d.SyncError,
				IgnoreSync: d.IgnoreSync, Corrupt: d.Corrupt, Delay: duration(d.Delay), Bandwidth: d.Bandwidth,
			}
		}
		out.Faults[i] = j
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	err := enc.Encode(out)
	return b.Bytes(), err
}

// UnmarshalJSON implements json.Unmarshaler. Unknown fields are an error,
// because a misspelt fault would silently not happen. Whether the plan makes
// sense is for [Plan.Validate] to say.
func (p *Plan) UnmarshalJSON(data []byte) error {
	var in planJSON
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil {
		return fmt.Errorf("fault: read plan: %w", err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("fault: read plan: there is something after the plan")
	}
	out := Plan{Heal: time.Duration(in.Heal), Buggify: (*sim.Buggify)(in.Buggify)}
	for _, j := range in.Faults {
		f := Fault{
			At: time.Duration(j.At), For: time.Duration(j.For),
			Crash: j.Crash, Kill: j.Kill, Stop: j.Stop, Pause: j.Pause, Flip: (*Flip)(j.Flip),
		}
		if n := j.Net; n != nil {
			f.Net = &net.Fault{
				Name: n.Name, Links: n.Links, Everywhere: n.Everywhere,
				Block: n.Block, SpareInFlight: n.SpareInFlight,
				Delay: time.Duration(n.Delay), Jitter: time.Duration(n.Jitter),
				Loss: n.Loss, Duplicate: n.Duplicate, Reorder: n.Reorder,
				ReorderDelay: time.Duration(n.ReorderDelay), Bandwidth: n.Bandwidth,
			}
		}
		if c := j.Clock; c != nil {
			f.Clock = &clock.Fault{Name: c.Name, Nodes: c.Nodes, Everywhere: c.Everywhere, Jump: time.Duration(c.Jump), Drift: c.Drift}
		}
		if d := j.Disk; d != nil {
			f.Disk = &disk.Fault{
				Name: d.Name, Nodes: d.Nodes, Everywhere: d.Everywhere, Full: d.Full,
				WriteError: d.WriteError, ReadError: d.ReadError, SyncError: d.SyncError,
				IgnoreSync: d.IgnoreSync, Corrupt: d.Corrupt, Delay: time.Duration(d.Delay), Bandwidth: d.Bandwidth,
			}
		}
		out.Faults = append(out.Faults, f)
	}
	*p = out
	return nil
}
