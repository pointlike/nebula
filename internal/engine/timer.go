package engine

import (
	"container/heap"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"nebula/internal/scheduler"
)

const maxDelayMs = 36500 * 24 * 60 * 60 * 1000

// DefaultMaxDelayMs is the cap for newly declared retry policies. Recorded
// policies always have an explicit cap, including zero for immediate retries.
const DefaultMaxDelayMs = maxDelayMs

// Retry limits ordinary attempts, including the first one. Preemptions
// and recovery repeats have independent budgets.
type Retry struct {
	Attempts    int        `json:"attempts"`
	DelayMs     int64      `json:"delayMs"`
	MaxDelayMs  int64      `json:"maxDelayMs"`
	Exponential bool       `json:"exponential,omitempty"`
	Jitter      bool       `json:"jitter,omitempty"`
	When        *RetryWhen `json:"when,omitempty"`
}

// RetryWhen narrows ordinary failures. Exit codes constrain only process
// failures, and select only processes when no kinds are listed.
type RetryWhen struct {
	Kinds     []string `json:"kinds,omitempty"`
	ExitCodes []int    `json:"exitCodes,omitempty"`
}

// Valid accepts an absent policy or a bounded attempt count and delays.
func (r *Retry) Valid() bool {
	return r == nil || (r.Attempts >= 1 && r.Attempts <= 1000 &&
		r.DelayMs >= 0 && r.DelayMs <= maxDelayMs && r.MaxDelayMs >= 0 && r.MaxDelayMs <= maxDelayMs && r.When.valid())
}

// ValidFor also excludes mutable operations, even when addressed directly by handler name.
func (r *Retry) ValidFor(handler string) bool {
	return r == nil || !strings.HasPrefix(handler, "workspace.") && r.Valid()
}

func (w *RetryWhen) valid() bool {
	if w == nil {
		return true
	}
	if w.Kinds != nil {
		if len(w.Kinds) == 0 || len(w.Kinds) > 2 {
			return false
		}
		for i, k := range w.Kinds {
			if k != "handler" && k != "process" || slices.Contains(w.Kinds[:i], k) {
				return false
			}
		}
	}
	if w.ExitCodes == nil {
		return w.Kinds != nil
	}
	if len(w.ExitCodes) == 0 || len(w.ExitCodes) > 255 || w.Kinds != nil && !slices.Contains(w.Kinds, "process") {
		return false
	}
	var seen [256]bool
	for _, code := range w.ExitCodes {
		if code < 1 || code > 255 || seen[code] {
			return false
		}
		seen[code] = true
	}
	return true
}

// Retryable identifies ordinary failures before any policy is applied.
func (f *Failure) Retryable() bool {
	return f != nil && (f.Kind == "handler" || f.Kind == "process")
}

func (w *RetryWhen) matches(f *Failure) bool {
	if !f.Retryable() {
		return false
	}
	if w == nil {
		return true
	}
	if f.Kind == "handler" {
		return slices.Contains(w.Kinds, "handler")
	}
	return (w.Kinds == nil || slices.Contains(w.Kinds, "process")) &&
		(w.ExitCodes == nil || f.ExitCode != nil && slices.Contains(w.ExitCodes, *f.ExitCode))
}

// The journal can be inspected without the run ID. Record the invocation
// seed only for jittered policies; replay also verifies it against the run.
func (p *Retry) JitterSeed(run string, id ID) uint32 {
	if p == nil || !p.Jitter {
		return 0
	}
	sum := sha256.Sum256([]byte("nebula:retry:v1\x00" + run + "\x00" + strconv.Itoa(int(id))))
	return binary.BigEndian.Uint32(sum[:])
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
	if result.Error == "" {
		return 0
	}
	delay, ok := n.Retry.Backoff(n.Attempts-n.Preemptions-n.Recoveries, result.Failure, n.jitterSeed)
	if !ok {
		return 0
	}
	return at + delay.Microseconds()
}

// Backoff returns the delay after an ordinary retryable failure, excluding
// preemptions and recovery repeats from the one-based attempt count.
func (p *Retry) Backoff(attempt int, failure *Failure, seed uint32) (time.Duration, bool) {
	if p == nil || attempt < 1 || attempt >= p.Attempts || !p.When.matches(failure) {
		return 0, false
	}
	delay := min(p.DelayMs, p.MaxDelayMs)
	if p.Exponential && delay > 0 {
		for i := 1; i < attempt && delay < p.MaxDelayMs; i++ {
			delay = min(2*delay, p.MaxDelayMs)
		}
	}
	if p.Jitter && delay > 1 {
		// Equal jitter, in whole milliseconds in [ceil(delay/2), delay].
		// Use 48 bits so the simulator's JS remainder is exact even at
		// the maximum delay. Only ordinary failures advance this sequence.
		sum := sha256.Sum256([]byte(strconv.FormatUint(uint64(seed), 10) + ":" + strconv.Itoa(attempt)))
		delay -= int64(binary.BigEndian.Uint64(sum[:])>>16) % (delay/2 + 1)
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
