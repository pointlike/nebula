package engine

import (
	"container/heap"
	"errors"
	"fmt"
	"nebula/internal/scheduler"
	"time"
)

const maxDelayMs = 36500 * 24 * 60 * 60 * 1000

// Retry limits ordinary attempts, including the first one. Preemptions
// and recovery repeats have independent budgets.
type Retry struct {
	Attempts    int   `json:"attempts"`
	DelayMs     int64 `json:"delayMs"`
	MaxDelayMs  int64 `json:"maxDelayMs"`
	Exponential bool  `json:"exponential,omitempty"`
}

// Valid accepts an absent policy or a bounded attempt count and delays.
func (r *Retry) Valid() bool {
	return r == nil || (r.Attempts >= 1 && r.Attempts <= 1000 &&
		r.DelayMs >= 0 && r.DelayMs <= maxDelayMs && r.MaxDelayMs >= 0 && r.MaxDelayMs <= maxDelayMs)
}

// Restarts and recoveries share the timer queue but neither consumes an
// ordinary retry nor advances its backoff.
func (n *Node) retryAt(at int64, result Result) int64 {
	if result.Failure != nil && result.Failure.Kind == "interrupted" && n.CanRepeat() {
		return at
	}
	if result.Failure != nil && result.Failure.Kind == "preempted" && n.Options != nil && n.Options.Preemption == "restart" && n.Preemptions < scheduler.MaxPreemptions {
		return at
	}
	if result.Error == "" || result.Failure == nil {
		return 0
	}
	if k := result.Failure.Kind; k != "handler" && k != "process" {
		return 0
	}
	delay, ok := n.Retry.Backoff(n.Attempts - n.Preemptions - n.Recoveries)
	if !ok {
		return 0
	}
	return at + delay.Microseconds()
}

// Backoff returns the delay after an ordinary retryable failure, excluding
// preemptions and recovery repeats from the one-based attempt count.
func (p *Retry) Backoff(attempt int) (time.Duration, bool) {
	if p == nil || attempt >= p.Attempts {
		return 0, false
	}
	delay := min(p.DelayMs, p.MaxDelayMs)
	if p.Exponential && delay > 0 {
		for i := 1; i < attempt && delay < p.MaxDelayMs; i++ {
			delay = min(2*delay, p.MaxDelayMs)
		}
	}
	return time.Duration(delay) * time.Millisecond, true
}

type Timer struct {
	Invocation ID    `json:"invocation"`
	Deadline   int64 `json:"deadline"` // Unix microseconds
}

// WaitingError is a successful suspension until a child, signal or deadline.
type WaitingError struct {
	WakeAt int64  `json:"wakeAt"`
	Reason string `json:"reason,omitempty"`
}

func (w *WaitingError) Error() string {
	return fmt.Sprintf("waiting until %s", time.UnixMicro(w.WakeAt).UTC().Format(time.RFC3339Nano))
}

var errLiveScope = errors.New("cannot suspend a run with a live mutable workspace; close the workspace before waiting")

// The trace owns the queue so inspection and replay check exactly the same
// firings. Order equal deadlines by first demand, never map iteration.
type timers []Timer

func (q timers) Len() int { return len(q) }
func (q timers) Less(i, j int) bool {
	return q[i].Deadline < q[j].Deadline ||
		(q[i].Deadline == q[j].Deadline && q[i].Invocation < q[j].Invocation)
}
func (q timers) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *timers) Push(v any)   { *q = append(*q, v.(Timer)) }
func (q *timers) Pop() any {
	last := len(*q) - 1
	item := (*q)[last]
	*q = (*q)[:last]
	return item
}

func (t *Trace) hasWaits() bool { return len(t.timers) != 0 || len(t.signals) != 0 || t.children != 0 }

func (n *Node) endWait(at int64) {
	n.EndedAt, n.DurationUs = at, max(0, at-n.StartedAt)
}

func (t *Trace) deadline() int64 {
	if len(t.signals) != 0 && (len(t.timers) == 0 || t.signals[0].Deadline <= t.timers[0].Deadline) {
		return t.signals[0].Deadline
	}
	if len(t.timers) != 0 {
		return t.timers[0].Deadline
	}
	if t.children != 0 {
		return ChildWake
	}
	return 0
}

// Public suspension codes contain no invocation names or signal keys.
const (
	WaitReasonSignal = "signal"
	WaitReasonSleep  = "sleep"
	WaitReasonRetry  = "retry"
	WaitReasonChild  = "child"
)

// WaitReason describes a durable suspension by its next scheduled wake.
// Signals win deadline ties; a child is the fallback when no deadline exists.
// Live workers can have pending timers too, but the run isn't suspended yet.
func (t *Trace) WaitReason() string {
	if t.Status != Waiting {
		return ""
	}
	if len(t.signals) != 0 && t.signals[0].Deadline == t.WakeAt {
		return WaitReasonSignal
	}
	if len(t.timers) != 0 {
		id := t.timers[0].Invocation
		if int(id) > len(t.Nodes) || t.Nodes[id-1].ID != id {
			return "" // The inspector may have windowed the graph.
		}
		switch t.Nodes[id-1].Kind {
		case "timer":
			return WaitReasonSleep
		case "step":
			return WaitReasonRetry
		}
	} else if t.children != 0 {
		return WaitReasonChild
	}
	return ""
}

func (t *Trace) schedule(timer Timer, at int64) error {
	id := timer.Invocation
	if id < 1 || int(id) > len(t.Nodes) || timer.Deadline < at || timer.Deadline-at > maxDelayMs*1000 {
		return fmt.Errorf("invalid timer for invocation %d", id)
	}
	n := &t.Nodes[id-1]
	if n.Kind != "timer" || n.Status != "pending" {
		return fmt.Errorf("unexpected timer for invocation %d", id)
	}
	if err := t.ready(n); err != nil {
		return err
	}
	n.Timing = &Timing{StartedAt: at}
	n.Status, n.Deadline = Waiting, timer.Deadline
	heap.Push(&t.timers, timer)
	return nil
}

func (t *Trace) checkTimer(e Event) error {
	if len(e.Timers) != 1 || len(t.timers) == 0 || e.Timers[0] != t.timers[0] || e.At < t.timers[0].Deadline {
		return errors.New("unexpected timer firing")
	}
	if len(t.signals) != 0 && t.signals[0].Deadline <= t.timers[0].Deadline {
		return errors.New("timer fired before a due signal")
	}
	n := &t.Nodes[e.Timers[0].Invocation-1]
	if n.Kind == "timer" {
		if len(e.Attempts) != 0 {
			return errors.New("unexpected attempt for sleep")
		}
		return nil
	}
	if len(e.Attempts) != 1 || e.Attempts[0].Invocation != n.ID {
		return errors.New("missing retry dispatch")
	}
	return t.checkAttempt(n, e.Attempts[0], e.Queued)
}

func (t *Trace) fire(e Event) {
	timer := heap.Pop(&t.timers).(Timer)
	n := &t.Nodes[timer.Invocation-1]
	if n.Kind == "timer" {
		n.Status = "passed"
		n.endWait(e.At)
		return
	}
	n.Status, n.Deadline = "pending", 0
	t.startAttempt(n, e.Attempts[0], e.At, e.Queued)
}
