package main

import (
	"sync"
	"time"

	"nebula/internal/scheduler"
)

const (
	queueWindow  = 30 * time.Minute
	queueSamples = int(queueWindow / sampleInterval)
)

type queueSample struct {
	At      int64 `json:"at"`
	Running int   `json:"running"`
	Queued  int   `json:"queued"`
}

// All configured queues share the coordinator's sampling clock. Record
// actual observations only; delayed ticks and leadership changes leave gaps.
type queueHistory struct {
	mu     sync.Mutex
	series map[string]*[queueSamples]queueSample
	next   int
	latest int64
}

func (h *queueHistory) record(at int64, states []scheduler.QueueState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if at <= h.latest {
		return
	}
	if h.series == nil {
		h.series = make(map[string]*[queueSamples]queueSample, len(states))
	}
	for _, q := range states {
		if h.series[q.Name] == nil {
			h.series[q.Name] = new([queueSamples]queueSample)
		}
		h.series[q.Name][h.next] = queueSample{At: at, Running: q.Running, Queued: q.Waiting}
	}
	h.latest, h.next = at, (h.next+1)%queueSamples
}

func (h *queueHistory) recent(name string, now int64) []queueSample {
	h.mu.Lock()
	defer h.mu.Unlock()
	series := h.series[name]
	if series == nil {
		return []queueSample{}
	}
	cutoff := now - queueWindow.Microseconds()
	out := make([]queueSample, 0, len(series))
	for i := range series {
		s := series[(h.next+i)%len(series)]
		if s.At != 0 && s.At >= cutoff && s.At <= now {
			out = append(out, s)
		}
	}
	return out
}
