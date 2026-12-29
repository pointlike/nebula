package insights

import (
	"slices"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

// The run's metrics object marks coverage for the whole projection, so
// steps with all-zero counters need no extra fields in the index.
type workMetrics struct {
	Hits         int   `json:"hits,omitempty"`
	Misses       int   `json:"misses,omitempty"`
	RetryTimeUs  int64 `json:"retryUs,omitempty"`
	UntimedRetry bool  `json:"untimedRetry,omitempty"`
}

type runMetrics struct {
	workMetrics
	QueueUs *int64 `json:"queueUs,omitempty"`
}

type stepMetrics struct {
	workMetrics
	RetriedPasses int     `json:"retriedPasses,omitempty"`
	Critical      int     `json:"critical,omitempty"`
	NoQueue       bool    `json:"noQueue,omitempty"`
	Queues        []int64 `json:"queues,omitempty"`
}

// A single call's queue time is already in Work.QueueUs. Only repeated
// names need individual samples for percentiles. Call before adding work.
func (d *Distribution) recordQueue(s *Step) {
	measured := s.Timed && s.timedQueue
	m := &d.Metrics
	if d.Count == 0 {
		m.NoQueue = !measured
		return
	}
	if d.Count == 1 {
		if !m.NoQueue {
			m.Queues = append(m.Queues, d.QueueUs)
		}
		m.NoQueue = false
	}
	if measured {
		m.Queues = append(m.Queues, s.QueueUs)
	}
}

// Use the validated trace and settlements already loaded by the indexer.
// Neither interval queries nor on-demand analysis pay for this projection.
func (x *execution) project() Projection {
	p := project(x.summary)
	if len(p.Steps) == 0 || len(x.events) == 0 {
		return p
	}

	// Measure the union of queue-only intervals, including a queued
	// cancellation. QueueUs on Work remains additive across attempts.
	detail := runs.Detail{Trace: engine.Trace{
		Status: p.Status, Nodes: x.nodes, EndedAt: x.events[len(x.events)-1].At,
	}}
	wall := detail.Measure(time.Time{})
	byID := make([]*stepMetrics, len(x.nodes)+1)
	hasQueue := wall.QueueUs > 0
	for i := range x.summary.Steps {
		step := &x.summary.Steps[i]
		byID[step.ID] = &p.Steps[step.Name].Metrics
		// A measured start or canceled queue can have zero delay.
		hasQueue = hasQueue || step.timedQueue ||
			((step.Status == engine.Canceled || step.Status == "blocked") && x.nodes[step.ID-1].QueuedAt > 0)
	}
	if hasQueue {
		p.Metrics.QueueUs = new(wall.QueueUs)
	}
	if p.ExecutionUs > 0 {
		x.summary.criticalPath(x.nodes, x.events, false)
		for _, id := range x.summary.CriticalPath {
			byID[id].Critical++
		}
	}

	// A node retains only its last cache result. Earlier attempts can
	// have made their own decisions. Keep keys and bypass reasons out.
	for i := range x.events {
		for j := range x.events[i].Results {
			r := &x.events[i].Results[j]
			if r.Cache == nil || r.Attempt == 0 {
				continue
			}
			m := byID[r.Invocation]
			if m == nil {
				continue
			}
			switch r.Cache.Status {
			case "hit":
				m.Hits++
				p.Metrics.Hits++
			case "miss":
				m.Misses++
				p.Metrics.Misses++
			}
		}
	}
	return p
}

// Retain individual queue samples only in reports that use them. Forecasts
// and revision step medians still consume the indexed Distribution directly.
type aggregate struct {
	Distribution
	step   bool
	legacy bool
}

func (a *aggregate) addWork(m workMetrics) {
	a.Metrics.Hits += m.Hits
	a.Metrics.Misses += m.Misses
	a.Metrics.RetryTimeUs += m.RetryTimeUs
	a.Metrics.UntimedRetry = a.Metrics.UntimedRetry || m.UntimedRetry
}

func (a *aggregate) recordRun(r Run) {
	a.record(r.Status, r.Work, r.DurationUs, true)
	// Run retry counts also exist in older projections.
	if r.Status == "passed" && r.Retries != 0 {
		a.Metrics.RetriedPasses++
	}
	if r.Metrics == nil {
		a.legacy = true
		return
	}
	a.addWork(r.Metrics.workMetrics)
	if r.Metrics.QueueUs != nil {
		a.Metrics.Queues = append(a.Metrics.Queues, *r.Metrics.QueueUs)
	}
}

func (a *aggregate) mergeStep(d *Distribution, measured bool) {
	a.merge(d)
	a.step = true
	if !measured {
		a.legacy = true
		return
	}
	a.addWork(d.Metrics.workMetrics)
	a.Metrics.RetriedPasses += d.Metrics.RetriedPasses
	a.Metrics.Critical += d.Metrics.Critical
	if d.Count == 1 && !d.Metrics.NoQueue {
		a.Metrics.Queues = append(a.Metrics.Queues, d.QueueUs)
	} else {
		a.Metrics.Queues = append(a.Metrics.Queues, d.Metrics.Queues...)
	}
}

func (a *aggregate) stats() Stats {
	s := a.Distribution.stats()
	m := &a.Metrics
	if decided := a.Passed + a.Failed; decided > 0 && (!a.step || !a.legacy) {
		s.FirstPassRate = new(float64(a.Passed-m.RetriedPasses) / float64(decided))
	}
	// Partial totals would make older/mixed windows look artificially cheap.
	if a.Count == 0 || a.legacy {
		return s
	}
	s.CacheHits, s.CacheMisses = new(m.Hits), new(m.Misses)
	if !m.UntimedRetry {
		s.RetryTimeUs = new(m.RetryTimeUs)
	}
	if n := len(m.Queues); n > 0 {
		slices.Sort(m.Queues)
		s.P95QueueUs = new(m.Queues[(95*n-1)/100])
	}
	if a.step && len(a.Durations) > 0 {
		s.CriticalRate = new(float64(m.Critical) / float64(len(a.Durations)))
	}
	return s
}
