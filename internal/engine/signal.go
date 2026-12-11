package engine

import (
	"container/heap"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// SignalWait registers one (name, key) for the lifetime of a named run.
type SignalWait struct {
	Invocation ID     `json:"invocation"`
	Name       string `json:"name"`
	Key        string `json:"key"`
	Deadline   int64  `json:"deadline"` // Unix microseconds
}

// SignalResolution records a receipt or, when ReceivedAt is zero, a timeout.
// The store restores Data from a private checkpoint for replay.
type SignalResolution struct {
	Invocation ID              `json:"invocation"`
	ReceivedAt int64           `json:"receivedAt"`
	Data       json.RawMessage `json:"-"`
	Digest     string          `json:"digest,omitempty"`
}

// SignalReader returns the first receipt or timeout due through the given
// Unix microsecond (inclusive), or a zero invocation if none is due.
type SignalReader interface {
	NextSignal(ctx context.Context, run string, through int64) (SignalResolution, error)
}

type signalKey struct{ name, key string }
type signalKeys map[signalKey]bool

var (
	// ErrSignalChanged means a receipt changed the next delivery while
	// the journal version stayed put. The failed append wrote nothing.
	ErrSignalChanged = fmt.Errorf("%w: signal selection changed", ErrConflict)
	errSignalReader  = errors.New("signal waits require a signal reader")
	signalName       = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$`)
	signalDigest     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func ValidSignalName(name string) bool { return signalName.MatchString(name) }

// ValidSignalText is shared by the run, wait and receipt boundaries. Match
// the SDK's whitespace check, which also treats the BOM as whitespace.
func ValidSignalText(value string) bool {
	return len(value) <= 256 && utf8.ValidString(value) && !strings.ContainsRune(value, 0) &&
		strings.ContainsFunc(value, func(r rune) bool { return r != '\ufeff' && !unicode.IsSpace(r) })
}

func (r *Run) signalWait(cmd Command, name string, at int64) (SignalWait, error) {
	if r.History == nil {
		return SignalWait{}, errors.New("signal waits require a named run with durable history")
	}
	if !ValidSignalText(r.ID) {
		return SignalWait{}, errors.New("signal waits require a nonblank run ID without NUL, up to 256 UTF-8 bytes")
	}
	if cmd.Options != nil || cmd.Retry != nil {
		return SignalWait{}, errors.New("signal waits do not support scheduling or retries")
	}
	var input struct {
		Key       string `json:"key"`
		TimeoutMs *int64 `json:"timeoutMs"`
	}
	if !utf8.Valid(cmd.Input) || json.Unmarshal(cmd.Input, &input) != nil ||
		input.TimeoutMs == nil || *input.TimeoutMs < 0 || *input.TimeoutMs > maxDelayMs {
		return SignalWait{}, fmt.Errorf("signal requires a key and integer timeoutMs between 0 and %d", maxDelayMs)
	}
	return SignalWait{cmd.ID, name, input.Key, at + 1000*(*input.TimeoutMs)}, nil
}

// Check duplicates before dispatch so a bad request can fail the pipeline
// cleanly. The same check applies when inspecting the recorded registration.
func (keys *signalKeys) add(w SignalWait, prior signalKeys) error {
	if !ValidSignalName(w.Name) {
		return fmt.Errorf("invalid signal name for invocation %d", w.Invocation)
	}
	if !ValidSignalText(w.Key) {
		return errors.New("signal key must be nonblank, at most 256 UTF-8 bytes and contain no NUL")
	}
	k := signalKey{w.Name, w.Key}
	if prior[k] || (*keys)[k] {
		return fmt.Errorf("duplicate signal wait for %q with key %q; reuse the original wait or choose a distinct key", w.Name, w.Key)
	}
	if *keys == nil {
		*keys = make(signalKeys)
	}
	(*keys)[k] = true
	return nil
}

func (t *Trace) registerSignal(w SignalWait, at int64) error {
	if w.Invocation < 1 || int(w.Invocation) > len(t.Nodes) || at <= 0 || w.Deadline < at || w.Deadline-at > maxDelayMs*1000 {
		return fmt.Errorf("invalid signal wait for invocation %d", w.Invocation)
	}
	n := &t.Nodes[w.Invocation-1]
	if n.Kind != "signal" || n.Name != w.Name || n.Status != "pending" {
		return fmt.Errorf("unexpected signal wait for invocation %d", w.Invocation)
	}
	if err := t.ready(n); err != nil {
		return err
	}
	if err := t.bindings().signalKeys.add(w, nil); err != nil {
		return err
	}
	n.Timing = &Timing{StartedAt: at}
	n.Status, n.SignalKey, n.Deadline = Waiting, w.Key, w.Deadline
	heap.Push(&t.signals, Timer{w.Invocation, w.Deadline})
	return nil
}

func (t *Trace) checkSignal(e Event) error {
	r := e.Signal
	if r == nil || r.Invocation < 1 || int(r.Invocation) > len(t.Nodes) || len(e.Results) != 0 ||
		len(e.Attempts) != 0 || len(e.Authorizations) != 0 || len(e.Timers) != 0 ||
		len(e.Invocations) != 0 || len(e.Settled) != 0 || len(e.Observations) != 0 {
		return errors.New("invalid signal resolution")
	}
	n := &t.Nodes[r.Invocation-1]
	if n.Kind != "signal" || n.Status != Waiting {
		return fmt.Errorf("unexpected signal resolution for invocation %d", r.Invocation)
	}
	due := n.Deadline
	if r.ReceivedAt != 0 {
		// Inspection sees only the digest. Live execution and replay require
		// the original JSON as well, checked before delivery below.
		if r.ReceivedAt < 0 || r.ReceivedAt >= n.Deadline || !signalDigest.MatchString(r.Digest) ||
			(r.Data != nil && (!utf8.Valid(r.Data) || !json.Valid(r.Data) || digest(r.Data) != r.Digest)) {
			return fmt.Errorf("invalid signal receipt for invocation %d", r.Invocation)
		}
		due = max(n.StartedAt, r.ReceivedAt)
	} else if r.Digest != "" || r.Data != nil {
		return errors.New("unexpected data on signal timeout")
	}
	if due > e.At || due > t.deadline() {
		return fmt.Errorf("out-of-order signal resolution for invocation %d", r.Invocation)
	}
	return nil
}

func (t *Trace) resolveSignal(e Event) {
	n := &t.Nodes[e.Signal.Invocation-1]
	n.Status, n.SignalStatus = "passed", "timeout"
	if e.Signal.ReceivedAt != 0 {
		n.SignalStatus = "received"
	}
	n.endWait(e.At)
	// Receipts needn't arrive in deadline order. Discard resolved deadlines
	// when they reach the head, keeping the earliest live wait at index zero.
	for len(t.signals) != 0 && t.Nodes[t.signals[0].Invocation-1].Status != Waiting {
		heap.Pop(&t.signals)
	}
}

func (s *execution) deliverSignal(ctx context.Context, r *SignalResolution) ([]Result, error) {
	if r == nil || (r.ReceivedAt != 0 && r.Data == nil) {
		return nil, errors.New("missing signal resolution or private checkpoint")
	}
	if err := s.commit(ctx, Event{Kind: Signaled, Signal: r}); err != nil {
		return nil, err
	}
	result := Result{Invocation: r.Invocation}
	if r.ReceivedAt == 0 {
		result.Output = json.RawMessage(`{"status":"timeout"}`)
	} else {
		const prefix = `{"status":"received","data":`
		data := make(json.RawMessage, 0, len(prefix)+len(r.Data)+1)
		data = append(data, prefix...)
		data = append(data, r.Data...)
		result.Output = append(data, '}')
	}
	return []Result{result}, nil
}

// Bound each read by the next sleep or retry. A late resume can have several
// overdue deadlines and receipts; deliver them in logical time order.
func (s *execution) pollSignal(ctx context.Context, now int64) ([]Result, error) {
	through := now
	if len(s.trace.timers) != 0 {
		through = min(through, s.trace.timers[0].Deadline)
	}
	r, err := s.run.Signals.NextSignal(ctx, s.id, through)
	if ctx.Err() != nil {
		return nil, s.cancel(ctx, s.pool.drain())
	}
	if err != nil {
		if s.trace.pending != 0 {
			return nil, s.reject(ctx, err)
		}
		return nil, err
	}
	if r.Invocation != 0 {
		s.signalPollAt = 0
		return s.deliverSignal(ctx, &r)
	}
	if s.trace.signals[0].Deadline <= through {
		// A due wait cannot disappear unless another writer claimed it.
		return nil, ErrConflict
	}
	s.signalPollAt = now + (100 * time.Millisecond).Microseconds()
	return nil, nil
}
