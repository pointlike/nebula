package insights

import (
	"strings"

	"nebula/internal/engine"
	"nebula/internal/resource"
)

type Identity struct {
	Project  string `json:"project"`
	Pipeline string `json:"pipeline"`
	Revision string `json:"revision"`
}

// Work counts physical work, including failed attempts, and separately
// accounts for external waits. Sums can exceed elapsed time for parallel
// runs. Missing measurements are distinct from measured zero.
type Work struct {
	QueueUs         int64  `json:"queueUs"`
	ExecutionUs     int64  `json:"executionUs"`
	SignalWaitUs    int64  `json:"signalWaitUs,omitempty"`
	SignalsReceived int    `json:"signalsReceived,omitempty"`
	SignalsTimedOut int    `json:"signalsTimedOut,omitempty"`
	Retries         int    `json:"retries"`
	Recoveries      int    `json:"recoveries,omitempty"`
	Preemptions     int    `json:"preemptions"`
	CPUUs           *int64 `json:"cpuUs,omitempty"`
	PeakMemoryBytes *int64 `json:"peakMemoryBytes,omitempty"`
	ReadBytes       *int64 `json:"readBytes,omitempty"`
	WrittenBytes    *int64 `json:"writtenBytes,omitempty"`
	ThrottledUs     *int64 `json:"throttledUs,omitempty"`
}

type Run struct {
	Identity
	ID         string `json:"id"`
	Status     string `json:"status"`
	StartedAt  int64  `json:"startedAt"`
	DurationUs int64  `json:"durationUs"`
	Work
	// ScanStats decodes just Run for the preceding period.
	Metrics *runMetrics `json:"metrics,omitempty"`
}

type Step struct {
	ID         engine.ID `json:"id"`
	Name       string    `json:"name"`
	Status     string    `json:"status"`
	DurationUs int64     `json:"durationUs"`
	Attempts   int       `json:"attempts"`
	Agent      string    `json:"agent,omitempty"`
	Work
	Timed         bool `json:"timed"`
	cacheHit      bool
	timedQueue    bool
	untimedRetry  bool
	memoryRequest int64
	retryTimeUs   int64
	startedAt     int64
	placement     Placement
}

// Placement contains only the comparable part of a worker assignment. Never
// retain binding, input, environment or affinity data in statistics.
type Placement struct {
	Agent  string `json:"agent,omitempty"`
	Pool   string `json:"pool,omitempty"`
	CPU    int64  `json:"cpu,omitempty"`
	Memory int64  `json:"memory,omitempty"`
	Disk   int64  `json:"disk,omitempty"`
}

func PlacementOf(n *engine.Node) Placement {
	p := Placement{Agent: n.Agent}
	if o := n.Options; o != nil {
		p.Pool = o.Requires.Pool
		p.CPU, p.Memory, p.Disk = o.Resources.CPUMillis, o.Resources.Memory, o.Resources.Disk
	}
	return p
}

type Observation struct {
	At int64 `json:"at"`
	engine.ObservationRecord
}

type Analysis struct {
	Run
	CriticalPath []engine.ID   `json:"criticalPath"`
	Steps        []Step        `json:"steps"`
	Observations []Observation `json:"observations"`
	childRoot    string
}

func sum(dst **int64, value *int64) {
	if value == nil {
		return
	}
	if *dst == nil {
		*dst = new(int64)
	}
	**dst += *value
}

func (w *Work) add(v Work) {
	w.QueueUs += v.QueueUs
	w.ExecutionUs += v.ExecutionUs
	w.SignalWaitUs += v.SignalWaitUs
	w.SignalsReceived += v.SignalsReceived
	w.SignalsTimedOut += v.SignalsTimedOut
	w.Retries += v.Retries
	w.Recoveries += v.Recoveries
	w.Preemptions += v.Preemptions
	sum(&w.CPUUs, v.CPUUs)
	sum(&w.ReadBytes, v.ReadBytes)
	sum(&w.WrittenBytes, v.WrittenBytes)
	sum(&w.ThrottledUs, v.ThrottledUs)
	if v.PeakMemoryBytes != nil && (w.PeakMemoryBytes == nil || *v.PeakMemoryBytes > *w.PeakMemoryBytes) {
		w.PeakMemoryBytes = v.PeakMemoryBytes
	}
}

// Return this attempt's execution time for retry accounting.
func (s *Step) attempt(queued int64, t *engine.Timing, u *resource.Usage) (duration int64, timed bool) {
	if t != nil && t.StartedAt != 0 {
		if queued != 0 {
			s.timedQueue = true
			s.QueueUs += max(0, t.StartedAt-queued)
		}
		if t.EndedAt != 0 {
			if s.startedAt == 0 || t.StartedAt < s.startedAt {
				s.startedAt = t.StartedAt
			}
			duration, timed = max(0, t.EndedAt-t.StartedAt), true
			s.Timed = true
			s.ExecutionUs += duration
		}
	}
	if u == nil {
		return duration, timed
	}
	if u.CPUSource != "" {
		sum(&s.CPUUs, &u.CPUUs)
	}
	if u.IOSource != "" {
		sum(&s.ReadBytes, &u.ReadBytes)
		sum(&s.WrittenBytes, &u.WrittenBytes)
	}
	if u.ThrottledSource != "" {
		sum(&s.ThrottledUs, &u.ThrottledUs)
	}
	if u.PeakMemorySource != "" && (s.PeakMemoryBytes == nil || u.PeakMemoryBytes > *s.PeakMemoryBytes) {
		s.PeakMemoryBytes = &u.PeakMemoryBytes
	}
	return duration, timed
}

// A slash in a user-supplied label must not alias a nested pipeline.
var escape = strings.NewReplacer("~", "~0", "/", "~1")

func EscapeName(label string) string { return escape.Replace(label) }

func summarize(id string, identity Identity, trace engine.Trace) Analysis {
	a := Analysis{
		Run:   Run{ID: id, Identity: identity, Status: trace.Status, StartedAt: trace.StartedAt, DurationUs: max(0, trace.DurationUs)},
		Steps: []Step{},
	}
	if engine.IsChildID(id) && len(trace.Nodes) != 0 {
		a.childRoot = trace.Nodes[0].Name
	}
	prefix := make([]string, len(trace.Nodes)+1)
	for i := range trace.Nodes {
		n := &trace.Nodes[i]
		if n.Kind == "pipeline" {
			prefix[n.ID] = prefix[n.Parent] + EscapeName(n.Name) + "/"
			continue
		}
		if n.Kind == "signal" {
			if n.Timing != nil {
				a.SignalWaitUs += n.DurationUs
			}
			switch n.SignalStatus {
			case "received":
				a.SignalsReceived++
			case "timeout":
				a.SignalsTimedOut++
			}
			continue
		}
		if n.Kind != "step" || n.ReusedFrom != 0 {
			continue
		}
		step := Step{ID: n.ID, Name: prefix[n.Parent] + EscapeName(n.Name), Status: n.Status, Attempts: n.CompletedAttempts, Agent: n.Agent}
		step.cacheHit = n.Cache != nil && n.Cache.Status == "hit"
		step.placement = PlacementOf(n)
		if n.Options != nil {
			step.memoryRequest = n.Options.Resources.Memory
		}
		step.Preemptions = n.Preemptions
		step.Recoveries = n.Recoveries
		// History, when present, includes the latest completed attempt even
		// during backoff. A restart is not a retry, and a canceled backoff
		// is not another attempt.
		if len(n.History) == 0 {
			step.attempt(n.QueuedAt, n.Timing, n.Usage)
		}
		for _, h := range n.History {
			duration, timed := step.attempt(h.QueuedAt, h.Timing, h.Usage)
			if h.Number < step.Attempts && h.Status != "preempted" && (h.Failure == nil || h.Failure.Kind != "interrupted") {
				step.Retries++
				step.untimedRetry = step.untimedRetry || !timed
				step.retryTimeUs += duration
			}
		}
		step.DurationUs = step.ExecutionUs
		a.Work.add(step.Work)
		a.Steps = append(a.Steps, step)
	}
	return a
}
