package engine

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"nebula/internal/scheduler"
)

var (
	ErrConflict      = errors.New("run history changed")
	ErrDiverged      = errors.New("replay diverged")
	ErrIndeterminate = errors.New("dispatched work has no recorded outcome; refusing to repeat it")
	ErrCanceled      = errors.New("run was canceled; use a new run ID")
	ErrShutdown      = errors.New("execution owner shutting down")
)

// History is append-only. Append must atomically check the expected event
// count, so competing processes cannot both acquire the same dispatch.
type History interface {
	Load(ctx context.Context, id string) ([]Event, error)
	Append(ctx context.Context, id string, version int, event Event) error
}

// IDs start at 1 in first-demand order. Dependency IDs always point backwards.
type ID int

type Invocation struct {
	ID      ID     `json:"id"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Handler string `json:"handler,omitempty"`
	Parent  ID     `json:"parent,omitempty"`
	Data    []ID   `json:"data,omitempty"`
	Control []ID   `json:"control,omitempty"`
}

// Named operations may share a handler, for example two build variants.
func (v Invocation) target() string { return cmp.Or(v.Handler, v.Name) }

func (v *Invocation) isWait() bool {
	return v.Kind == "timer" || v.Kind == "signal" || v.Kind == "child"
}

// An attempt identifies physical work, distinct from its logical invocation.
type Attempt struct {
	Options    *scheduler.Options `json:"options,omitempty"`
	Invocation ID                 `json:"invocation"`
	Retry      *Retry             `json:"retry,omitempty"`
	JitterSeed uint32             `json:"jitterSeed,omitempty"`
	Recovery   string             `json:"recovery,omitempty"`
	Number     int                `json:"number"`
	InputHash  string             `json:"inputHash"`
	Input      json.RawMessage    `json:"-"` // transient first attempt input, never in the journal
}

// Reuse records the original command for replay and subsequent reruns.
// It never enters the physical attempt queue. Position is the zero-based
// index among step commands in this turn, excluding timers and other waits.
type Reuse struct {
	Attempt
	ReusedFrom ID  `json:"reusedFrom"`
	Position   int `json:"position"`
}

// Authorization is the durable point after which missing results are
// indeterminate. Ready attempts can be reconstructed from their commands.
type Authorization struct {
	Invocation ID     `json:"invocation"`
	Number     int    `json:"number"`
	Agent      string `json:"agent"`
}

type Settlement struct {
	ID     ID     `json:"id"`
	Status string `json:"status"`
}

// ObservationRecord is explicit, public application telemetry. The owning
// event supplies its time and position; it never schedules an attempt.
type ObservationRecord struct {
	Kind        string            `json:"kind"`
	Name        string            `json:"name,omitempty"`
	Description string            `json:"description,omitempty"`
	Value       float64           `json:"value"`
	Labels      map[string]string `json:"labels,omitempty"`
	Level       string            `json:"level,omitempty"`
	Message     string            `json:"message,omitempty"`
	Fields      json.RawMessage   `json:"fields,omitempty"`
}

// Changes describes orchestration work since the last turn. Executor outcomes
// are separate: they must be committed before the next continuation runs.
type Changes struct {
	Invocations  []Invocation        `json:"invocations,omitempty"`
	Settled      []Settlement        `json:"settled,omitempty"`
	Observations []ObservationRecord `json:"observations,omitempty"`
}

type Event struct {
	Kind       string `json:"kind"`
	At         int64  `json:"at"`
	Definition string `json:"definition,omitempty"`
	StartHash  string `json:"startHash,omitempty"`
	Rerun      *Rerun `json:"rerun,omitempty"`
	Changes
	Authorizations []Authorization   `json:"authorizations,omitempty"`
	Queued         bool              `json:"queued,omitempty"` // A fired retry requires separate authorization.
	Joined         bool              `json:"joined,omitempty"` // Recovery extends a delivery before its continuation.
	Timers         []Timer           `json:"timers,omitempty"`
	Signals        []SignalWait      `json:"signals,omitempty"`
	Signal         *SignalResolution `json:"signal,omitempty"`
	Children       []ChildRequest    `json:"children,omitempty"`
	WakeAt         int64             `json:"wakeAt,omitempty"`
	WaitReason     string            `json:"waitReason,omitempty"`
	// Adapter data is private and is never part of the journal.
	Input       json.RawMessage `json:"-"`
	ChildOutput json.RawMessage `json:"-"`
	ResumeKey   string          `json:"-"`
	ResumeData  []byte          `json:"-"`
	Private     bool            `json:"-"`
	BindingUses []string        `json:"-"` // logical scopes checked at the authorization fence
	Attempts    []Attempt       `json:"attempts,omitempty"`
	// Ready checkpoints inherited results with their commands, before
	// any physical sibling can be authorized.
	Reused []Reuse `json:"reused,omitempty"`
	// Completed and ChildCompleted carry ordered deliveries, possibly
	// extended by Joined receipts. Terminal events may contain undelivered
	// outcomes collected while stopping the remaining workers.
	Results     []Result `json:"results,omitempty"`
	OutputHash  string   `json:"outputHash,omitempty"`
	FailureHash string   `json:"failureHash,omitempty"`
	Failure     string   `json:"failure,omitempty"`
	Issue       *Failure `json:"issue,omitempty"`
}

const (
	Started        = "started"
	Ready          = "ready"
	Authorized     = "authorized"
	Dispatched     = "dispatched"
	Advanced       = "advanced"
	Completed      = "completed"
	ChildCompleted = "child_completed"
	Waiting        = "waiting"
	Fired          = "fired"
	Signaled       = "signaled"
	Finished       = "finished"
	Canceled       = "canceled"
)

// A replay consumes the existing prefix without writing it again. Only the
// first new decision can extend history.
type journal struct {
	store     History
	verify    func(context.Context, string, json.RawMessage) error
	id        string
	past      []Event
	version   int
	trace     Trace
	private   bool
	committed map[ID]func()
}

func (r *Run) open(ctx context.Context) (*journal, error) {
	j := &journal{store: r.History, verify: r.Verify, id: r.ID, private: r.Private}
	if r.History == nil && (r.Resume || r.ID != "") {
		return nil, errors.New("a named run requires history")
	}
	if r.History != nil && (r.ID == "" || r.Definition == "") {
		return nil, errors.New("history requires a run ID and definition fingerprint")
	}
	if r.Resume {
		events, err := r.History.Load(ctx, r.ID)
		if err != nil {
			return nil, err
		}
		if len(events) == 0 {
			return nil, fmt.Errorf("run %q not found", r.ID)
		}
		if events[len(events)-1].Kind == Canceled {
			return nil, ErrCanceled
		}
		if r.ExpectedVersion != 0 && (len(events) != r.ExpectedVersion || events[len(events)-1].Kind != Waiting) {
			return nil, ErrConflict
		}
		j.past = events
	}
	err := j.commit(ctx, Event{Kind: Started, Definition: r.Definition, Input: r.Input, ResumeData: r.StartData, Rerun: r.Rerun})
	if err == nil && r.Resume {
		// Avoid recopying the graph as each recorded turn is replayed.
		// Reserve space only: commit still validates every declaration in order.
		j.trace.Nodes = slices.Grow(j.trace.Nodes, invocationCount(j.past))
	}
	return j, err
}

func invocationCount(events []Event) int {
	count := 0
	for i := range events {
		count += len(events[i].Invocations)
	}
	return count
}

func (j *journal) replaying() bool { return j.version < len(j.past) }

func (j *journal) commit(ctx context.Context, event Event) error {
	if j.replaying() {
		want := j.past[j.version]
		if want.Kind != event.Kind || want.Definition != event.Definition || want.Joined != event.Joined ||
			event.Rerun != nil && !event.Rerun.Equal(want.Rerun) ||
			want.Queued != event.Queued || !slices.Equal(want.Authorizations, event.Authorizations) ||
			want.WakeAt != event.WakeAt || !slices.Equal(want.Timers, event.Timers) || !slices.Equal(want.Signals, event.Signals) ||
			!slices.EqualFunc(want.Children, event.Children, sameChild) ||
			want.OutputHash != event.OutputHash || want.Failure != event.Failure ||
			!slices.EqualFunc(want.Attempts, event.Attempts, sameAttempt) || !slices.Equal(want.Settled, event.Settled) ||
			!slices.EqualFunc(want.Observations, event.Observations, sameObservation) ||
			!slices.EqualFunc(want.Invocations, event.Invocations, sameInvocation) {
			return fmt.Errorf("%w at event %d (%s)", ErrDiverged, j.version+1, want.Kind)
		}
		event = want
	} else if j.store != nil && event.At == 0 {
		event.At = time.Now().UnixMicro()
	}
	claim := j.store != nil && !j.replaying() && event.isWake()
	if claim {
		if err := j.trace.checkWake(event); err != nil {
			return err
		}
	} else if err := j.trace.apply(event); err != nil {
		return err
	}
	// A terminal failure may also contain successful, undelivered results
	// from siblings drained by the scheduler. Verify those on replay too.
	if j.replaying() && j.verify != nil && event.Kind != ChildCompleted {
		for _, result := range event.Results {
			if result.Error != "" {
				continue
			}
			node := &j.trace.Nodes[result.Invocation-1]
			if err := j.verify(ctx, node.target(), result.Output); err != nil {
				return fmt.Errorf("recover %s (%d): %w", node.Name, node.ID, err)
			}
		}
	}
	if j.store != nil && !j.replaying() {
		// Once a decision is made, finish its commit even if a cancellation
		// arrives mid-write. Check the original context before more work.
		if ctx.Done() != nil {
			var stop context.CancelFunc
			ctx, stop = context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer stop()
		}
		event.Private = j.private
		if event.Kind == Waiting {
			// A display hint only. Replay checks WakeAt and the actual waits,
			// including for journals written before this field existed.
			event.WaitReason = j.trace.WaitReason()
		}
		if event.Kind != ChildCompleted {
			for i := range event.Results {
				r := &event.Results[i]
				r.Handler = j.trace.Nodes[r.Invocation-1].target()
			}
		}
		if err := j.store.Append(ctx, j.id, j.version, event); err != nil {
			return fmt.Errorf("record %s for run %q: %w", event.Kind, j.id, err)
		}
		if claim {
			j.trace.applyWake(event)
		}
		for _, result := range event.Results {
			if ack := j.committed[result.Invocation]; ack != nil {
				delete(j.committed, result.Invocation)
				if result.Acknowledgeable() {
					ack()
				}
			}
		}
	}
	j.version++
	return nil
}

// A writer extending the prefix, or competing to claim a recovered ready
// batch, may terminate it. A pure replay cannot cancel another owner.
func (j *journal) cancel(ctx context.Context, results []Result) error {
	// A service stopping at a safe boundary isn't a request to cancel
	// the run. Preserve queued work for replay. Always commit drained
	// attempt outcomes, including uncertainty after a remote disconnect.
	if len(results) == 0 && context.Cause(ctx) == ErrShutdown {
		return ErrShutdown
	}
	if j.store == nil || j.replaying() || (j.version == len(j.past) && j.trace.queued == 0) {
		return ctx.Err()
	}
	event := Event{Kind: Canceled, Results: results, Failure: ctx.Err().Error(), Issue: classify(ctx.Err())}
	return errors.Join(ctx.Err(), j.commit(ctx, event))
}

func sameAttempt(a, b Attempt) bool {
	// Input is an optional inspection preview. Only the full digest is a
	// replay invariant, including for histories written without previews.
	return a.Invocation == b.Invocation && a.Number == b.Number && a.InputHash == b.InputHash &&
		a.Recovery == b.Recovery && sameOptions(a.Options, b.Options) && a.JitterSeed == b.JitterSeed && a.Retry.Equal(b.Retry)
}

func (a *Retry) Equal(b *Retry) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil || a.Attempts != b.Attempts || a.DelayMs != b.DelayMs ||
		a.MaxDelayMs != b.MaxDelayMs || a.Exponential != b.Exponential || a.Jitter != b.Jitter {
		return false
	}
	x, y := a.When, b.When
	return x == y || x != nil && y != nil && slices.Equal(x.Kinds, y.Kinds) && slices.Equal(x.ExitCodes, y.ExitCodes)
}

func sameOptions(a, b *scheduler.Options) bool {
	if a == b {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Equal(*b)
}

func sameInvocation(a, b Invocation) bool {
	return a.ID == b.ID && a.Kind == b.Kind && a.Name == b.Name && a.Handler == b.Handler && a.Parent == b.Parent &&
		slices.Equal(a.Data, b.Data) && slices.Equal(a.Control, b.Control)
}

func sameObservation(a, b ObservationRecord) bool {
	return a.Kind == b.Kind && a.Name == b.Name && a.Description == b.Description &&
		a.Value == b.Value && maps.Equal(a.Labels, b.Labels) &&
		a.Level == b.Level && a.Message == b.Message && bytes.Equal(a.Fields, b.Fields)
}

func (j *journal) finish(ctx context.Context, turn Turn, failure, cleanup error, remaining []Result) (json.RawMessage, error) {
	if errors.Is(failure, ErrGroupTimeout) && j.replaying() {
		// Admission expired before this wake could claim its waiting
		// prefix. Only the coordinator can terminate it.
		return nil, failure
	}
	event := Event{Kind: Finished, Changes: turn.Changes, Results: remaining}
	if cleanup != nil {
		// On replay the recorded message already includes any pipeline failure.
		if !j.replaying() {
			cleanup = errors.Join(failure, cleanup)
		}
		failure = cleanup
		event.Failure = failure.Error()
		event.Issue = &Failure{Kind: "cleanup"}
	} else if failure != nil {
		event.Failure = cmp.Or(failure.Error(), "pipeline failed")
		event.Issue = &Failure{Kind: "pipeline"}
		if p, ok := failure.(protocolError); ok && (p.kind == "environment" || p.kind == "binding" || p.kind == "rerun") {
			event.Issue.Kind = p.kind
		}
		if errors.Is(failure, scheduler.ErrAccess) {
			event.Issue.Kind = "agent_access"
		}
		if errors.Is(failure, ErrGroupTimeout) {
			event.Issue.Kind = queueTimeout
		}
	} else if j.store != nil {
		event.OutputHash = digest(turn.Output)
		event.ChildOutput = turn.Output
	}
	if err := j.commit(ctx, event); err != nil {
		return nil, err
	}
	if j.replaying() {
		return nil, fmt.Errorf("%w: trailing events", ErrDiverged)
	}
	if failure != nil {
		return nil, failure
	}
	return turn.Output, nil
}
