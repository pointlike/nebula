package scheduler

import (
	"slices"
	"sync/atomic"
	"time"
)

// From an in-memory scheduling pass to a long-running pipeline. The last,
// unbounded bucket is implicit.
var durationBounds = [...]time.Duration{
	time.Microsecond, 5 * time.Microsecond, 25 * time.Microsecond,
	100 * time.Microsecond, 500 * time.Microsecond,
	time.Millisecond, 5 * time.Millisecond, 10 * time.Millisecond,
	25 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond,
	250 * time.Millisecond, 500 * time.Millisecond,
	time.Second, 2500 * time.Millisecond, 5 * time.Second, 10 * time.Second,
	30 * time.Second, time.Minute, 5 * time.Minute, 15 * time.Minute, time.Hour,
}

// DurationHistogram records nonnegative durations. Its zero value is ready for use.
// Like the atomics it contains, it must not be copied after first use.
type DurationHistogram struct {
	bins    [len(durationBounds) + 1]atomic.Uint64
	seconds atomic.Uint64
	nanos   atomic.Uint64
}

func (h *DurationHistogram) Observe(d time.Duration) {
	d = max(0, d)
	i, _ := slices.BinarySearch(durationBounds[:], d)
	h.bins[i].Add(1)
	// Keep whole seconds out of the nanosecond accumulator: the sum of
	// many concurrent, long-running operations can exceed a time.Duration.
	if d >= time.Second {
		h.seconds.Add(uint64(d / time.Second))
		d %= time.Second
	}
	h.nanos.Add(uint64(d))
}

// DurationSnapshot has inline storage so neither observing nor sampling a
// histogram allocates, and a snapshot never aliases live or pooled storage.
type DurationSnapshot struct {
	Count      uint64                              `json:"count"`
	SumSeconds float64                             `json:"sumSeconds"`
	Buckets    [len(durationBounds)]DurationBucket `json:"buckets"`
}

type DurationBucket struct {
	LE    float64 `json:"le"` // Inclusive upper bound in seconds.
	Count uint64  `json:"count"`
}

// Snapshot reads each disjoint bin once. Even with concurrent observations,
// cumulative counts are monotonic and the +Inf bucket always equals Count.
// The sum is sampled independently.
func (h *DurationHistogram) Snapshot() DurationSnapshot {
	var s DurationSnapshot
	for i, limit := range durationBounds {
		s.Count += h.bins[i].Load()
		s.Buckets[i] = DurationBucket{LE: limit.Seconds(), Count: s.Count}
	}
	s.Count += h.bins[len(durationBounds)].Load()
	s.SumSeconds = float64(h.seconds.Load()) + float64(h.nanos.Load())/float64(time.Second)
	return s
}
