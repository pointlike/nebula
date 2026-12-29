package engine

import (
	"container/heap"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"nebula/internal/environment"
	"nebula/internal/resource"
	"nebula/internal/scheduler"
)

// Trace is the same projection used during execution and offline inspection.
// It retains the graph and statuses, not the step payloads.
type Trace struct {
	Status     string   `json:"status"`
	Rerun      *Rerun   `json:"rerun,omitempty"`
	Nodes      []Node   `json:"invocations"`
	Error      string   `json:"error,omitempty"`
	Failure    *Failure `json:"failure,omitempty"`
	StartedAt  int64    `json:"startedAt,omitempty"`
	EndedAt    int64    `json:"endedAt,omitempty"`
	DurationUs int64    `json:"durationUs,omitempty"`

	WakeAt   int64 `json:"wakeAt,omitempty"`
	timers   timers
	signals  timers
	children int
	pending  int
	queued   int
	bound    *bindings
}

// Keep optional run-wide indexes off the ordinary steps-only path.
type bindings struct {
	signalKeys   signalKeys
	environments map[string]*environment.Spec
	workspaces   map[ID]string
}

func (t *Trace) bindings() *bindings {
	if t.bound == nil {
		t.bound = new(bindings)
	}
	return t.bound
}

type AttemptDetail struct {
	Agent        string `json:"agent,omitempty"`
	AuthorizedAt int64  `json:"authorizedAt,omitempty"`
	Number       int    `json:"number"`
	Status       string `json:"status"`
	QueuedAt     int64  `json:"queuedAt,omitempty"`
	*Timing
	Usage   *resource.Usage `json:"usage,omitempty"`
	Error   string          `json:"error,omitempty"`
	Failure *Failure        `json:"failure,omitempty"`
	RetryAt int64           `json:"retryAt,omitempty"`
}

type Node struct {
	ReusedFrom   ID                 `json:"reusedFrom,omitempty"`
	Recovery     string             `json:"recovery,omitempty"`
	Recoveries   int                `json:"recoveries,omitempty"`
	Preemptions  int                `json:"preemptions,omitempty"`
	Options      *scheduler.Options `json:"options,omitempty"`
	Agent        string             `json:"agent,omitempty"`
	AuthorizedAt int64              `json:"authorizedAt,omitempty"`
	Deadline     int64              `json:"deadline,omitempty"`
	SignalKey    string             `json:"signalKey,omitempty"`
	SignalStatus string             `json:"signalStatus,omitempty"`
	ChildID      string             `json:"childId,omitempty"`
	Retry        *Retry             `json:"retry,omitempty"`
	History      []AttemptDetail    `json:"history,omitempty"`
	Usage        *resource.Usage    `json:"usage,omitempty"`
	Progress     *Progress          `json:"progress,omitempty"` // live overlay only
	Invocation
	Status string `json:"status"`
	// Attempts is the current dispatch number, even while queued.
	// CompletedAttempts counts physical outcomes, excluding canceled queue entries.
	Attempts          int        `json:"attempts,omitempty"`
	CompletedAttempts int        `json:"-"`
	Error             string     `json:"error,omitempty"`
	Cache             *CacheInfo `json:"cache,omitempty"`
	Failure           *Failure   `json:"failure,omitempty"`
	QueuedAt          int64      `json:"queuedAt,omitempty"`
	*Timing
	QueueUs    int64 `json:"queueUs,omitempty"`
	DurationUs int64 `json:"durationUs,omitempty"`
	jitterSeed uint32
}

// CanRepeat reports whether the invocation still has its one recovery
// attempt. A remote authorization also needs a definitive receipt check.
func (n *Node) CanRepeat() bool { return n.Recovery == "repeat" && n.Recoveries == 0 }

func Inspect(events []Event) (Trace, error) {
	var t Trace
	// Unlike live execution, inspection already has every declaration. Reserve
	// space once, but only expose nodes as their events pass validation.
	t.Nodes = slices.Grow(t.Nodes, invocationCount(events))
	for i := range events {
		if events[i].Joined && (events[i].Kind != Completed || i == 0 || !events[i-1].hasDelivery()) {
			return Trace{}, fmt.Errorf("event %d: unexpected delivery extension", i+1)
		}
		if err := t.apply(events[i]); err != nil {
			return Trace{}, fmt.Errorf("event %d: %w", i+1, err)
		}
	}
	if t.Status == "" {
		return Trace{}, errors.New("empty run history")
	}
	return t, nil
}

func (e *Event) hasDelivery() bool {
	switch e.Kind {
	case Ready:
		return len(e.Reused) != 0
	case Signaled, ChildCompleted:
		return true
	case Fired:
		return len(e.Attempts) == 0
	case Completed:
		return e.Joined || slices.ContainsFunc(e.Results, func(r Result) bool { return r.RetryAt == 0 })
	}
	return false
}

func (e *Event) isWake() bool {
	return e.Kind == Fired || e.Kind == Signaled || e.Kind == ChildCompleted
}

// A wake competes with new receipts even after the journal version has
// been checked. Keep validation read-only until its claim succeeds.
func (t *Trace) checkWake(e Event) error {
	if (t.Status != "running" && t.Status != Waiting) || len(e.Signals) != 0 || len(e.Children) != 0 {
		return fmt.Errorf("unexpected %s event", e.Kind)
	}
	switch e.Kind {
	case ChildCompleted:
		return t.checkChildren(e)
	case Signaled:
		return t.checkSignal(e)
	}
	if e.Signal != nil {
		return errors.New("unexpected signal metadata on timer firing")
	}
	return t.checkTimer(e)
}

func (t *Trace) applyWake(e Event) {
	t.Status, t.WakeAt = "running", 0
	switch e.Kind {
	case ChildCompleted:
		t.resolveChildren(e)
	case Signaled:
		t.resolveSignal(e)
	case Fired:
		t.fire(e)
	}
}

func (t *Trace) apply(e Event) error {
	if e.Rerun != nil && e.Kind != Started || len(e.Reused) != 0 && e.Kind != Ready {
		return fmt.Errorf("unexpected rerun metadata on %s event", e.Kind)
	}
	if len(e.Results) != 0 && len(e.Reused) == 0 && e.Kind != Completed && e.Kind != ChildCompleted && e.Kind != Finished && e.Kind != Canceled {
		return fmt.Errorf("unexpected results on %s event", e.Kind)
	}
	if e.isWake() {
		if err := t.checkWake(e); err != nil {
			return err
		}
		t.applyWake(e)
		return nil
	}
	if e.Signal != nil || (len(e.Signals) != 0 && e.Kind != Ready && e.Kind != Dispatched) {
		return fmt.Errorf("unexpected signal metadata on %s event", e.Kind)
	}
	if len(e.Children) != 0 && e.Kind != Ready && e.Kind != Dispatched {
		return fmt.Errorf("unexpected child requests on %s event", e.Kind)
	}
	if t.Status == "" && e.Kind == Started {
		t.Status = "running"
		t.Rerun = e.Rerun
		t.StartedAt = e.At
		return nil
	}
	if t.Status != "running" && !(t.Status == Waiting && e.Kind == Canceled) {
		return fmt.Errorf("unexpected %s event", e.Kind)
	}
	switch e.Kind {
	case Waiting:
		if t.pending != 0 || !t.hasWaits() || t.deadline() != e.WakeAt {
			return errors.New("unexpected suspension")
		}
		t.Status, t.WakeAt = Waiting, e.WakeAt
		return nil
	case Completed:
		if len(e.Results) == 0 {
			return errors.New("empty completion")
		}
		return t.complete(e)
	case Authorized:
		return t.authorize(e)
	case Ready, Dispatched:
		if len(e.Attempts) == 0 && len(e.Reused) == 0 && e.waitCount() == 0 {
			return errors.New("empty dispatch")
		}
		if err := t.update(e.Changes); err != nil {
			return err
		}
		if e.waitCount() != 0 {
			if err := t.registerWaits(&e); err != nil {
				return err
			}
		}
		if err := t.dispatch(e.Attempts, e.At, e.Kind == Ready); err != nil {
			return err
		}
		if len(e.Reused) != 0 {
			return t.inherit(e)
		}
		return nil
	case Advanced:
		if (t.pending == 0 && !t.hasWaits()) || (len(e.Invocations) == 0 && len(e.Settled) == 0 && len(e.Observations) == 0) {
			return errors.New("unexpected orchestration changes")
		}
		return t.update(e.Changes)
	case Finished, Canceled:
		if len(e.Results) != t.pending-t.queued || (e.Kind == Finished && e.Failure == "" && (t.pending != 0 || t.hasWaits())) {
			return errors.New("missing or mismatched attempt results")
		}
		if err := t.complete(e); err != nil {
			return err
		}
		if err := t.update(e.Changes); err != nil {
			return err
		}
		t.WakeAt = 0
		t.timers, t.signals, t.bound = nil, nil, nil
		t.pending, t.queued, t.children = 0, 0, 0
		t.EndedAt, t.Failure = e.At, e.Issue
		t.DurationUs = max(0, e.At-t.StartedAt)
		t.Status = "passed"
		if e.Kind == Canceled || e.Failure != "" {
			status := "blocked"
			t.Status, t.Error = "failed", e.Failure
			if e.Issue != nil && e.Issue.Kind == "agent_access" {
				t.Error = scheduler.ErrAccess.Error()
			}
			if e.Kind == Canceled {
				t.Status, status = Canceled, Canceled
			}
			for i := range t.Nodes {
				n := &t.Nodes[i]
				if n.Status == Ready || n.Status == "pending" || n.Status == Waiting {
					if (n.Kind == "signal" || n.Kind == "child") && n.Status == Waiting {
						n.endWait(e.At)
					} else {
						n.Deadline = 0
					}
					n.Status = status
				}
			}
		}
		return nil
	default:
		return fmt.Errorf("unexpected %s event", e.Kind)
	}
}

func (e *Event) waitCount() int { return len(e.Timers) + len(e.Signals) + len(e.Children) }

func (t *Trace) registerWaits(e *Event) error {
	for _, timer := range e.Timers {
		if err := t.schedule(timer, e.At); err != nil {
			return err
		}
	}
	for _, wait := range e.Signals {
		if err := t.registerSignal(wait, e.At); err != nil {
			return err
		}
	}
	for _, child := range e.Children {
		if err := t.registerChild(child, e.At); err != nil {
			return err
		}
	}
	return nil
}

func (t *Trace) update(changes Changes) error {
	t.Nodes = slices.Grow(t.Nodes, len(changes.Invocations))
	for _, v := range changes.Invocations {
		if v.ID != ID(len(t.Nodes)+1) || v.Name == "" || v.Parent < 0 || v.Parent >= v.ID {
			return fmt.Errorf("invalid invocation %d", v.ID)
		}
		if v.Kind != "step" && v.Kind != "pipeline" && v.Kind != "join" && !v.isWait() {
			return fmt.Errorf("unknown invocation kind %q", v.Kind)
		}
		if v.Parent != 0 && t.Nodes[v.Parent-1].Kind != "pipeline" {
			return fmt.Errorf("invocation %d has a non-pipeline parent", v.ID)
		}
		for _, deps := range [][]ID{v.Data, v.Control} {
			for _, dep := range deps {
				if dep <= 0 || dep >= v.ID {
					return fmt.Errorf("invalid dependency %d for invocation %d", dep, v.ID)
				}
			}
		}
		t.Nodes = append(t.Nodes, Node{Invocation: v, Status: "pending"})
	}
	for _, s := range changes.Settled {
		if s.ID <= 0 || int(s.ID) > len(t.Nodes) || t.Nodes[s.ID-1].Status != "pending" {
			return fmt.Errorf("unexpected settlement for invocation %d", s.ID)
		}
		if s.Status != "passed" && s.Status != "failed" && s.Status != "blocked" {
			return fmt.Errorf("invalid status for invocation %d", s.ID)
		}
		n := &t.Nodes[s.ID-1]
		if s.Status == "passed" && (n.Kind == "step" || n.isWait()) {
			return fmt.Errorf("%s %d cannot succeed without a result", n.Kind, s.ID)
		}
		n.Status = s.Status
	}
	return nil
}

func (t *Trace) ready(n *Node) error {
	for _, dep := range n.Data {
		if t.Nodes[dep-1].Status != "passed" {
			return fmt.Errorf("invocation %d needs result %d", n.ID, dep)
		}
	}
	for _, dep := range n.Control {
		if status := t.Nodes[dep-1].Status; status == Ready || status == "pending" || status == "dispatched" || status == Waiting {
			return fmt.Errorf("invocation %d awaits control dependency %d", n.ID, dep)
		}
	}
	return nil
}

func (t *Trace) dispatch(attempts []Attempt, at int64, queued bool) error {
	for _, a := range attempts {
		n, err := t.checkCommand(a, queued)
		if err != nil {
			return err
		}
		t.startAttempt(n, a, at, queued)
	}
	return nil
}

// Check every command before settling any of them. A sibling in the same
// turn cannot already have consumed an inherited output as a dependency.
func (t *Trace) inherit(e Event) error {
	if t.Rerun == nil || t.Rerun.Source == "" || t.Rerun.Only || (t.Rerun.Mode != "selected" && t.Rerun.Mode != "failed") ||
		len(e.Reused) != len(e.Results) || len(e.Authorizations) != 0 || e.Joined {
		return errors.New("invalid inherited delivery")
	}
	prev := -1
	for _, u := range e.Reused {
		if u.ReusedFrom != u.Invocation || u.Position <= prev || u.Position >= len(e.Attempts)+len(e.Reused) || !digestPattern.MatchString(u.InputHash) {
			return fmt.Errorf("invalid inherited command for invocation %d", u.Invocation)
		}
		prev = u.Position
		n, err := t.checkCommand(u.Attempt, true)
		if err != nil {
			return err
		}
		n.ReusedFrom, n.Options, n.Retry, n.Recovery = u.ReusedFrom, u.Options, u.Retry, u.Recovery
	}
	for _, r := range e.Results {
		if r.Invocation < 1 || int(r.Invocation) > len(t.Nodes) || r.status() != "passed" ||
			r.Attempt != 0 || r.RetryAt != 0 || r.Cache != nil || r.Usage != nil || r.Timing != nil || r.Failure != nil ||
			r.Output != nil && !json.Valid(r.Output) {
			return fmt.Errorf("invalid inherited result for invocation %d", r.Invocation)
		}
		n := &t.Nodes[r.Invocation-1]
		if n.ReusedFrom == 0 || n.Status != "pending" {
			return fmt.Errorf("unexpected inherited result for invocation %d", n.ID)
		}
		n.Status = "passed"
	}
	return nil
}

func (t *Trace) checkCommand(a Attempt, queued bool) (*Node, error) {
	if a.Invocation <= 0 || int(a.Invocation) > len(t.Nodes) {
		return nil, fmt.Errorf("unknown invocation %d", a.Invocation)
	}
	n := &t.Nodes[a.Invocation-1]
	if n.Status != "pending" || n.ReusedFrom != 0 {
		return nil, fmt.Errorf("unexpected command for invocation %d", n.ID)
	}
	if err := t.checkAttempt(n, a, queued); err != nil {
		return nil, err
	}
	if a.Options != nil && a.Options.Environment != nil {
		if err := t.bindings().bindEnvironment(a.Options.Environment); err != nil {
			return nil, err
		}
	}
	if n.Parent != 0 {
		if err := t.bindWorkspace(&n.Invocation, a.Options); err != nil {
			return nil, err
		}
	}
	return n, nil
}

func (t *Trace) checkAttempt(n *Node, a Attempt, queued bool) error {
	if n.Kind != "step" || a.Number != n.Attempts+1 {
		return fmt.Errorf("unexpected attempt for invocation %d", n.ID)
	}
	if err := t.ready(n); err != nil {
		return err
	}
	if a.Recovery != "" {
		if err := n.checkRecovery(a.Recovery); err != nil {
			return err
		}
	}
	if a.Number > 1 && a.Recovery != n.Recovery {
		return fmt.Errorf("changed recovery policy for invocation %d", n.ID)
	}
	if a.Options != nil {
		if !queued && a.Options.Environment != nil {
			return errors.New("execution environment requires admission")
		}
		if !queued && len(a.Options.Bindings) != 0 {
			return errors.New("bindings require admission")
		}
		if err := a.Options.ValidateFor(n.target()); err != nil {
			return err
		}
	}
	if a.Number > 1 && !sameOptions(n.Options, a.Options) {
		return fmt.Errorf("changed retry scheduling for invocation %d", n.ID)
	}
	if a.Retry != nil && !a.Retry.ValidFor(n.target()) || a.JitterSeed != 0 && (a.Retry == nil || !a.Retry.Jitter) {
		return fmt.Errorf("invalid retry policy for invocation %d", n.ID)
	}
	if a.Number > 1 {
		limit := 1
		if n.Retry != nil {
			limit = n.Retry.Attempts
		}
		if a.Number > limit+n.Preemptions+n.Recoveries || !n.Retry.Equal(a.Retry) || n.jitterSeed != a.JitterSeed {
			return fmt.Errorf("invalid retry policy for invocation %d", n.ID)
		}
	}
	return nil
}

func (t *Trace) startAttempt(n *Node, a Attempt, at int64, queued bool) {
	if a.Number > 1 {
		n.Error, n.Failure, n.Timing, n.Cache = "", nil, nil, nil
		n.Usage = nil
		n.QueueUs, n.DurationUs = 0, 0
	}
	n.Retry, n.Options, n.Recovery = a.Retry, a.Options, a.Recovery
	n.jitterSeed = a.JitterSeed
	n.Agent, n.AuthorizedAt = "", 0
	n.Status, n.Attempts = "dispatched", a.Number
	n.QueuedAt = at
	if queued {
		n.Status = Ready
		t.queued++
	}
	t.pending++
}

func (t *Trace) authorize(e Event) error {
	if len(e.Authorizations) == 0 {
		return errors.New("empty authorization")
	}
	for _, a := range e.Authorizations {
		if a.Invocation < 1 || int(a.Invocation) > len(t.Nodes) || a.Agent == "" {
			return errors.New("invalid execution authorization")
		}
		n := &t.Nodes[a.Invocation-1]
		if n.Status != Ready || n.Attempts != a.Number {
			return fmt.Errorf("unexpected execution authorization for invocation %d", n.ID)
		}
		if until := n.Options.QueueDeadline(n.QueuedAt); until != 0 && e.At >= until {
			return fmt.Errorf("authorization after queue timeout for invocation %d", n.ID)
		}
		n.Status, n.Agent, n.AuthorizedAt = Dispatched, a.Agent, e.At
		t.queued--
	}
	return nil
}

// Inspection may see only the checkpoint, without its private output.
func (r *Result) status() string {
	switch {
	case r.Error != "" && len(r.Output) == 0:
		if r.Failure != nil && (r.Failure.Kind == "canceled" || r.Failure.Kind == "timeout") {
			return Canceled
		}
		return "failed"
	case r.Error == "" && (len(r.Output) != 0 || r.Checkpoint != nil):
		return "passed"
	}
	return ""
}

func (t *Trace) complete(e Event) error {
	for _, result := range e.Results {
		id := result.Invocation
		if id <= 0 || int(id) > len(t.Nodes) {
			return fmt.Errorf("unexpected result for invocation %d", id)
		}
		node := &t.Nodes[id-1]
		if result.Failure != nil && result.Failure.Kind == queueTimeout {
			until := node.Options.QueueDeadline(node.QueuedAt)
			if e.Kind != Completed || node.Status != Ready || until == 0 || e.At < until ||
				result.Attempt != 0 || result.Timing != nil || result.RetryAt != 0 || result.status() != "failed" {
				return fmt.Errorf("unexpected queue timeout for invocation %d", id)
			}
			node.Status, node.Error, node.Failure = "failed", result.Error, result.Failure
			node.QueueUs = e.At - node.QueuedAt
			t.queued--
			continue
		}
		if node.Status != Dispatched {
			return fmt.Errorf("unexpected result for invocation %d", id)
		}
		node.Cache = result.Cache
		node.Usage = result.Usage
		node.Timing, node.Failure = result.Timing, result.Failure
		if result.Timing != nil {
			node.DurationUs = max(0, node.EndedAt-node.StartedAt)
			node.QueueUs = max(0, node.StartedAt-node.QueuedAt)
		}
		node.Status, node.Error = result.status(), result.Error
		if node.Status == "" {
			return fmt.Errorf("step %q: invalid recorded result", node.Name)
		}
		// Only a cancellation before work starts has no physical attempt.
		if result.Attempt == node.Attempts {
			node.CompletedAttempts++
		} else if result.Attempt != 0 || node.Status != Canceled || result.Timing != nil {
			return fmt.Errorf("unexpected attempt result for invocation %d", id)
		}
		var retryAt int64
		if e.Kind == Completed {
			retryAt = node.retryAt(e.At, result)
		}
		if result.RetryAt != retryAt {
			return fmt.Errorf("invalid retry deadline for invocation %d", id)
		}
		if result.Failure != nil {
			switch result.Failure.Kind {
			case "preempted":
				if node.Options == nil || node.Options.Preemption != "restart" || node.Preemptions >= scheduler.MaxPreemptions {
					return fmt.Errorf("invalid preemption for invocation %d", id)
				}
				node.Status = "preempted"
				node.Preemptions++
			case "interrupted":
				if retryAt <= 0 || result.Error == "" {
					return fmt.Errorf("invalid recovery for invocation %d", id)
				}
				node.Status = "interrupted"
				node.Recoveries++
			}
		}
		if node.Retry != nil || node.Options != nil && node.Options.Preemption == "restart" || node.Recovery == "repeat" {
			node.History = append(node.History, AttemptDetail{
				Agent: node.Agent, AuthorizedAt: node.AuthorizedAt, Usage: node.Usage,
				Number: node.Attempts, Status: node.Status, QueuedAt: node.QueuedAt, Timing: node.Timing, Error: node.Error, Failure: node.Failure, RetryAt: retryAt,
			})
		}
		if retryAt != 0 {
			node.Status, node.Deadline = Waiting, retryAt
			heap.Push(&t.timers, Timer{Invocation: id, Deadline: retryAt})
		}
	}
	t.pending -= len(e.Results)
	return nil
}
