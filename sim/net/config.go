package net

import (
	"errors"
	"fmt"
	"math"
	"time"
)

// Latency describes how long packets travel: Base, plus a uniformly random
// part of Jitter, plus, for a TailChance fraction of packets, an exponential
// delay with mean TailMean.
type Latency struct {
	// Base is the minimum.
	Base time.Duration
	// Jitter is the width of the uniform part.
	Jitter time.Duration
	// TailChance is the probability of a slow packet.
	TailChance float64
	// TailMean is the mean extra delay of a slow packet.
	TailMean time.Duration
	// TailMax caps the extra delay of a slow packet. Zero means no cap.
	TailMax time.Duration
}

func (l Latency) validate() error {
	return errors.Join(
		notNegative("Latency.Base", l.Base),
		notNegative("Latency.Jitter", l.Jitter),
		probability("Latency.TailChance", l.TailChance),
		notNegative("Latency.TailMean", l.TailMean),
		notNegative("Latency.TailMax", l.TailMax),
	)
}

// Burst describes loss that comes in bursts, as the Gilbert-Elliott model: the
// link is either good or bad, and may change before each packet. The zero
// value never loses anything.
type Burst struct {
	// Enter is the probability per packet that a good link turns bad.
	Enter float64
	// Exit is the probability per packet that a bad link recovers. Bursts last
	// 1/Exit packets on average.
	Exit float64
	// Loss is the probability that a packet is lost while the link is bad.
	Loss float64
}

func (b Burst) validate() error {
	err := errors.Join(
		probability("Burst.Enter", b.Enter),
		probability("Burst.Exit", b.Exit),
		probability("Burst.Loss", b.Loss),
	)
	if err == nil && b.Enter > 0 && b.Exit == 0 {
		err = errors.New("Burst.Exit is 0, so a burst would never end")
	}
	return err
}

// DefaultReorderDelay is the ReorderDelay of links that reorder packets but
// do not say by how much.
const DefaultReorderDelay = 50 * time.Millisecond

// LinkConfig is the normal behaviour of a link. The zero value is a perfect
// link: instant, reliable and infinitely fast.
type LinkConfig struct {
	// Latency is the travel time.
	Latency Latency
	// Ordered keeps packets in the order they were sent, as on a TCP
	// connection: a packet that would overtake an earlier one waits for it.
	// Packets that are duplicated or picked by Reorder are exempt.
	// Without Ordered, packets overtake each other whenever the latency
	// says so.
	Ordered bool
	// Loss is the probability that a packet is lost, independently of others.
	Loss float64
	// Burst adds loss that comes in bursts.
	Burst Burst
	// Duplicate is the probability that a packet arrives twice. The second
	// copy trails the first by another random latency.
	Duplicate float64
	// Reorder is the probability that a packet is held up on the way by a
	// random time of up to ReorderDelay while later ones pass it.
	Reorder float64
	// ReorderDelay is the longest such delay. Zero means DefaultReorderDelay.
	ReorderDelay time.Duration
	// Bandwidth is how many bytes per second the link carries. Packets queue
	// for it at the sender, and packets that get lost on the way use it too.
	// Zero means unlimited.
	Bandwidth int64
	// QueueLimit drops a packet that would queue for longer than this. Zero
	// means the queue is unlimited.
	QueueLimit time.Duration
}

func (c LinkConfig) validate() error {
	return errors.Join(
		c.Latency.validate(),
		probability("Loss", c.Loss),
		c.Burst.validate(),
		probability("Duplicate", c.Duplicate),
		probability("Reorder", c.Reorder),
		notNegative("ReorderDelay", c.ReorderDelay),
		notNegative("Bandwidth", c.Bandwidth),
		notNegative("QueueLimit", c.QueueLimit),
	)
}

// Override gives some links their own behaviour.
type Override struct {
	// Links are the links concerned.
	Links []Link
	// Config replaces Config.Default on them.
	Config LinkConfig
}

// Config is the normal behaviour of a network.
type Config struct {
	// Default applies to every link without an override.
	Default LinkConfig
	// Overrides apply to single links, for example the slow ones between two
	// data centers. If several name the same link, the last one wins.
	Overrides []Override
}

func (c Config) validate() error {
	if err := c.Default.validate(); err != nil {
		return fmt.Errorf("net: default link: %w", err)
	}
	for i, o := range c.Overrides {
		if err := errors.Join(validateLinks(o.Links), o.Config.validate()); err != nil {
			return fmt.Errorf("net: override %d: %w", i, err)
		}
	}
	return nil
}

// LAN returns the behaviour of a healthy network within one data center: well
// under a millisecond, with the odd slow packet and no loss.
func LAN() LinkConfig {
	return LinkConfig{Latency: Latency{
		Base: 100 * time.Microsecond, Jitter: 300 * time.Microsecond,
		TailChance: 0.01, TailMean: 2 * time.Millisecond, TailMax: 20 * time.Millisecond,
	}}
}

// WAN returns the behaviour of a link between two regions: tens of
// milliseconds and a little loss.
func WAN() LinkConfig {
	return LinkConfig{
		Latency: Latency{
			Base: 40 * time.Millisecond, Jitter: 10 * time.Millisecond,
			TailChance: 0.02, TailMean: 30 * time.Millisecond, TailMax: 300 * time.Millisecond,
		},
		Loss: 0.001,
	}
}

// Hostile returns a link that loses, repeats and reorders packets so often
// that every retry and deduplication path of a protocol gets used.
func Hostile() LinkConfig {
	return LinkConfig{
		Latency: Latency{
			Base: time.Millisecond, Jitter: 20 * time.Millisecond,
			TailChance: 0.05, TailMean: 100 * time.Millisecond, TailMax: time.Second,
		},
		Loss:      0.1,
		Burst:     Burst{Enter: 0.01, Exit: 0.2, Loss: 0.9},
		Duplicate: 0.1,
		Reorder:   0.1, ReorderDelay: 200 * time.Millisecond,
	}
}

func probability(name string, p float64) error {
	if math.IsNaN(p) || p < 0 || p > 1 {
		return fmt.Errorf("%s is %v, want a probability between 0 and 1", name, p)
	}
	return nil
}

func notNegative[T ~int64](name string, v T) error {
	if v < 0 {
		return fmt.Errorf("%s is negative: %v", name, v)
	}
	return nil
}
