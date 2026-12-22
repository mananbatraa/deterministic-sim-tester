package model

import (
	"math"
	"testing"
	"time"
)

func TestTransmission(t *testing.T) {
	for _, tt := range []struct {
		size uint64
		bw   int64
		want time.Duration
	}{
		{0, 1, 0},
		{1, 1, time.Second},
		{1, 3, 333333334}, // rounded up
		{1500, 125_000_000, 12 * time.Microsecond},
		{9_223_372_036, 1, 9_223_372_036 * time.Second}, // the longest that fits
		{9_223_372_037, 1, math.MaxInt64},
		{18_446_744_074, 1, math.MaxInt64}, // needs more than 64 bits
		{math.MaxInt64, 1, math.MaxInt64},
		{math.MaxInt64, math.MaxInt64, time.Second},
	} {
		if got := Transmission(tt.size, tt.bw); got != tt.want {
			t.Errorf("Transmission(%d, %d) = %d, want %d", tt.size, tt.bw, got, tt.want)
		}
	}
}

func TestUniformIncludesBothEnds(t *testing.T) {
	if lo, hi := Uniform(0, 5), Uniform(math.MaxUint64, 5); lo != 0 || hi != 5 {
		t.Errorf("range [%d, %d], want [0, 5]", lo, hi)
	}
}

// Two decisions about one packet must not share a random value.
func TestEither(t *testing.T) {
	for _, tt := range [][3]float64{{0, 0, 0}, {0.1, 0, 0.1}, {0, 0.1, 0.1}, {1, 0.5, 1}, {1, 1, 1}, {0.5, 0.5, 0.75}} {
		if got := Either(tt[0], tt[1]); got != tt[2] {
			t.Errorf("Either(%v, %v) = %v, want %v", tt[0], tt[1], got, tt[2])
		}
	}
}

func TestAddTimeSaturates(t *testing.T) {
	const hi, lo = time.Duration(math.MaxInt64), time.Duration(math.MinInt64)
	for _, tt := range [][3]time.Duration{
		{1, 2, 3}, {1, -2, -1}, {hi, 0, hi}, {hi, 1, hi}, {1, hi, hi}, {hi - 1, 1, hi},
		{lo, -1, lo}, {-1, lo, lo}, {lo + 1, -1, lo}, {hi, lo, -1}, {lo, hi, -1},
	} {
		if got := AddTime(tt[0], tt[1]); got != tt[2] {
			t.Errorf("AddTime(%d, %d) = %d, want %d", tt[0], tt[1], got, tt[2])
		}
	}
}
