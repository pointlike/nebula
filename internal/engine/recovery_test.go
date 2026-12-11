package engine_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

func TestRecoveryCrashBoundaries(t *testing.T) {
	for _, cut := range []string{engine.Completed, engine.Fired, engine.Authorized} {
		t.Run(cut, func(t *testing.T) {
			db := journal(t)
			run := scheduled(t, failCompletion{db}, "local")
			turn := batch(1)
			const input = ` { "v": 12 } `
			cmd := &turn.Commands[0]
			cmd.Recovery, cmd.Input = "repeat", json.RawMessage(input)
			cmd.Options = &scheduler.Options{Resources: scheduler.Resources{CPUMillis: 250}}
			cmd.Retry = &engine.Retry{Attempts: 5}
			var calls atomic.Int32
			run.Steps["echo"] = func(ctx context.Context, b json.RawMessage) (engine.Result, error) {
				if string(b) != input || engine.Placement(ctx).Resources.CPUMillis != 250 {
					t.Errorf("changed input or placement: %s %+v", b, engine.Placement(ctx))
				}
				b[1] = '!'
				return engine.Result{Output: json.RawMessage(fmt.Sprint(calls.Add(1)))}, nil
			}
			if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
				t.Fatal(err)
			}
			run.History, run.Resume = fault{History: db, after: cut}, true
			cmd.Recovery = "stop"
			if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, engine.ErrDiverged) {
				t.Fatalf("changed recovery plan: %v", err)
			}
			cmd.Recovery = "repeat"
			if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) || calls.Load() != 1 {
				t.Fatalf("crash at %s: %v, calls %d", cut, err, calls.Load())
			}
			events := load(t, db)
			decision := events[3]
			r := decision.Results[0]
			if decision.Kind != engine.Completed || r.Invocation != 1 || r.Attempt != 1 ||
				r.Failure.Kind != "interrupted" || r.Timing != nil || r.RetryAt != decision.At || r.RetryAt == 0 {
				t.Fatalf("recovery decision: %+v", decision)
			}
			tr, _ := engine.Inspect(events)
			if n := tr.Nodes[0]; n.Recovery != "repeat" || n.Recoveries != 1 || n.CanRepeat() || n.History[0].Status != "interrupted" {
				t.Fatalf("recovery not charged on scheduling: %+v", n)
			}
			run.History = db
			for range 2 {
				out, err := run.Execute(t.Context(), once(turn))
				if cut == engine.Authorized {
					if !errors.Is(err, engine.ErrIndeterminate) || !strings.Contains(err.Error(), "attempt 2") ||
						!strings.Contains(err.Error(), "local") || !strings.Contains(err.Error(), "echo") || calls.Load() != 1 {
						t.Fatalf("repeated twice: %s %v, calls %d", out, err, calls.Load())
					}
				} else if err != nil || string(out) != "2" || calls.Load() != 2 {
					t.Fatalf("resume: %s %v, calls %d", out, err, calls.Load())
				}
			}
			events = load(t, db)
			fired := events[4]
			if fired.Kind != engine.Fired || !fired.Queued || fired.Attempts[0].Number != 2 ||
				fired.Attempts[0].InputHash != events[1].Attempts[0].InputHash || fired.Attempts[0].Recovery != "repeat" ||
				events[5].Kind != engine.Authorized || events[5].Authorizations[0].Number != 2 {
				t.Fatalf("repeat bypassed admission: %+v", events)
			}
			fired.Attempts[0].Recovery = ""
			if _, err := engine.Inspect(events); err == nil {
				t.Fatal("accepted a policy change in a later attempt")
			}
		})
	}
}

// Both owners have read the same interrupted dispatch before either can
// record a decision. Only the successful append may release new work.
type concurrentRecovery struct {
	engine.History
	loaded atomic.Int32
	gate   chan struct{}
}

func (h *concurrentRecovery) Load(ctx context.Context, id string) ([]engine.Event, error) {
	events, err := h.History.Load(ctx, id)
	if h.loaded.Add(1) == 2 {
		close(h.gate)
	}
	select {
	case <-h.gate:
		return events, err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func TestRecoveryCompetingWriters(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := journal(t)
	run := scheduled(t, fault{History: db, after: engine.Dispatched}, "local")
	run.Scheduler = nil
	turn := batch(1)
	turn.Commands[0].Recovery = "repeat"
	if _, err := run.Execute(ctx, once(turn)); !errors.Is(err, diskError) {
		t.Fatal(err)
	}
	run.Resume, run.History = true, &concurrentRecovery{History: db, gate: make(chan struct{})}
	var starts atomic.Int32
	run.Steps["echo"] = func(ctx context.Context, input json.RawMessage) (engine.Result, error) {
		events, err := db.Load(ctx, "job")
		if err != nil || len(events) != 4 || events[2].Kind != engine.Completed || events[3].Kind != engine.Fired {
			t.Errorf("unfenced execution: %v, %+v", err, events)
		}
		starts.Add(1)
		return engine.Result{Output: input}, nil
	}
	done := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := run.Execute(ctx, once(turn))
			done <- err
		}()
	}
	a, b := <-done, <-done
	if a == nil {
		a, b = b, a
	}
	if !errors.Is(a, engine.ErrConflict) || b != nil || starts.Load() != 1 {
		t.Fatalf("owners: %v, %v; starts: %d", a, b, starts.Load())
	}
	run.Steps, run.History = nil, db
	if _, err := run.Execute(ctx, once(turn)); err != nil {
		t.Fatalf("terminal replay required a handler: %v", err)
	}
}

func TestLiveLossAndRetryBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		db := journal(t)
		run := scheduled(t, db, "remote")
		turn := batch(1)
		turn.Commands[0].Recovery = "repeat"
		turn.Commands[0].Retry = &engine.Retry{Attempts: 3, DelayMs: 1000, MaxDelayMs: 8000, Exponential: true}
		var offers, acks []int
		run.Offer = func(_ context.Context, a engine.Assignment) (engine.Reservation, error) {
			offers = append(offers, a.Attempt)
			if string(a.Input) != "0" || a.Invocation != 1 {
				t.Errorf("changed assignment: %+v", a)
			}
			return engine.Reservation{Start: func(_ context.Context, b json.RawMessage) (engine.Result, error) {
				b[0] = '9'
				switch a.Attempt {
				case 1, 3:
					return engine.Result{}, errors.New("transient failure")
				case 2:
					return engine.Result{}, fmt.Errorf("lost connection: %w", engine.ErrOutcomeLost)
				default:
					return engine.Result{Output: b}, nil
				}
			}, Committed: func() { acks = append(acks, a.Attempt) }}, nil
		}
		for _, delay := range []time.Duration{time.Second, 2 * time.Second} {
			start := time.Now()
			var wait *engine.WaitingError
			if _, err := run.Execute(t.Context(), once(turn)); !errors.As(err, &wait) || wait.WakeAt != start.Add(delay).UnixMicro() {
				t.Fatalf("expected backoff %v: %v", delay, err)
			}
			time.Sleep(delay)
			run.Resume = true
		}
		for range 2 {
			if out, err := run.Execute(t.Context(), once(turn)); err != nil || string(out) != "9" {
				t.Fatalf("resume: %s %v", out, err)
			}
		}
		trace, _ := engine.Inspect(load(t, db))
		n := trace.Nodes[0]
		if !slices.Equal(offers, []int{1, 2, 3, 4}) || !slices.Equal(acks, []int{1, 3, 4}) ||
			n.Recoveries != 1 || n.Attempts != 4 || n.History[1].Status != "interrupted" || n.History[1].Timing == nil {
			t.Fatalf("offers %v, acks %v, trace %+v", offers, acks, n)
		}
	})
}

func TestOnlyExplicitLiveLossMayRepeat(t *testing.T) {
	if !errors.Is(engine.ErrOutcomeLost, engine.ErrIndeterminate) {
		t.Fatal("lost outcomes must remain indeterminate")
	}
	for _, tc := range []struct {
		name, policy, kind string
		err                error
		calls              int
	}{
		{"default", "", "indeterminate", engine.ErrOutcomeLost, 1},
		{"stop", "stop", "indeterminate", engine.ErrOutcomeLost, 1},
		{"exhausted", "repeat", "indeterminate", engine.ErrOutcomeLost, 2},
		{"untrusted", "repeat", "indeterminate", engine.ErrIndeterminate, 1},
		{"invalid output", "repeat", "invalid-result", nil, 1},
		{"protocol", "repeat", "invalid-input", engine.InvalidInput(engine.ErrOutcomeLost), 1},
		{"canceled", "repeat", "canceled", context.Canceled, 1},
		{"timeout", "repeat", "timeout", context.DeadlineExceeded, 1},
		{"conflict", "repeat", "indeterminate", engine.ErrConflict, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := journal(t)
			run := scheduled(t, db, "local")
			run.Scheduler = nil
			turn := batch(1)
			turn.Commands[0].Recovery = tc.policy
			turn.Commands[0].Retry = &engine.Retry{Attempts: 4}
			var calls int
			run.Steps["echo"] = func(context.Context, json.RawMessage) (engine.Result, error) {
				calls++
				return engine.Result{}, tc.err
			}
			for range 2 {
				_, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
					if results == nil {
						return turn, nil
					}
					if len(results) != 1 || results[0].Failure.Kind != tc.kind || results[0].Attempt != tc.calls {
						t.Fatalf("unexpected delivery: %+v", results)
					}
					return engine.Turn{}, errors.New(results[0].Error)
				})
				if err == nil || errors.Is(err, engine.ErrDiverged) || calls != tc.calls {
					t.Fatalf("resume=%t: %v, calls=%d", run.Resume, err, calls)
				}
				run.Resume, run.Steps = true, nil
			}
			trace, _ := engine.Inspect(load(t, db))
			if n := trace.Nodes[0]; n.Recovery != tc.policy || n.Recoveries != tc.calls-1 || trace.Status != "failed" {
				t.Fatalf("unexpected terminal facts: %+v", n)
			}
		})
	}
}

// Use a real ready plan but choose an exact cut through mixed
// authorizations without depending on goroutine/lease ordering.
func interruptedBatch(t *testing.T, turn engine.Turn, agents ...string) engine.Run {
	t.Helper()
	db := journal(t)
	run := scheduled(t, fault{History: db, after: engine.Ready}, "local")
	if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
		t.Fatal(err)
	}
	e := engine.Event{Kind: engine.Authorized, At: time.Now().UnixMicro()}
	for i, agent := range agents {
		e.Authorizations = append(e.Authorizations, engine.Authorization{Invocation: turn.Commands[i].ID, Number: 1, Agent: agent})
	}
	if err := db.Append(t.Context(), run.ID, 2, e); err != nil {
		t.Fatal(err)
	}
	run.Resume, run.History = true, db
	return run
}

func TestRecoveryKeepsVerifiedSiblings(t *testing.T) {
	turn := batch(5)
	for i := range turn.Commands {
		turn.Commands[i].Recovery = "repeat"
	}
	run := interruptedBatch(t, turn, "local", "agent-2", "agent-3", "agent-4")
	var checked, acked []engine.ID
	var starts atomic.Int32
	run.Steps["echo"] = func(_ context.Context, b json.RawMessage) (engine.Result, error) {
		starts.Add(1)
		return engine.Result{Output: b}, nil
	}
	available := false
	run.Reconcile = func(ctx context.Context, runID string, n engine.Node) (engine.Receipt, error) {
		checked = append(checked, n.ID)
		switch n.ID {
		case 2:
			if !available {
				return engine.Receipt{}, engine.ErrIndeterminate
			}
		case 3:
			return engine.Receipt{}, engine.ErrOutcomeLost
		case 4:
		default:
			t.Fatalf("reconciling queued or local step %d", n.ID)
		}
		return engine.Receipt{Output: json.RawMessage("42"), Committed: func() {
			tr, _ := engine.Inspect(load(t, run.History))
			if tr.Nodes[n.ID-1].Status != "passed" {
				t.Fatal("receipt acknowledged before its checkpoint")
			}
			acked = append(acked, n.ID)
		}}, nil
	}
	for range 2 {
		_, err := run.Execute(t.Context(), once(turn))
		if !errors.Is(err, engine.ErrIndeterminate) || starts.Load() != 0 {
			t.Fatalf("unresolved sibling released work: %v, starts=%d", err, starts.Load())
		}
		events := load(t, run.History)
		if len(events) != 4 || events[3].Kind != engine.Completed || len(events[3].Results) != 1 ||
			events[3].Results[0].Invocation != 4 || !slices.Equal(acked, []engine.ID{4}) {
			t.Fatalf("lost or duplicated a receipt: %+v, acknowledgements %v", events, acked)
		}
	}
	available = true
	for range 2 {
		out, err := run.Execute(t.Context(), once(turn))
		if err != nil || string(out) != "0" || starts.Load() != 3 {
			t.Fatalf("resume: %s %v, starts %d", out, err, starts.Load())
		}
	}
	if !slices.Equal(checked, []engine.ID{2, 3, 4, 2, 3, 2, 3}) || !slices.Equal(acked, []engine.ID{4, 2}) {
		t.Fatalf("checked %v, acknowledged %v", checked, acked)
	}
	trace, _ := engine.Inspect(load(t, run.History))
	for i, want := range []int{1, 0, 1, 0, 0} {
		if n := trace.Nodes[i]; n.Recoveries != want || n.Attempts != 1+want {
			t.Errorf("unexpected attempt: %+v", n)
		}
	}
}

func TestUnknownLocalDoesNotHideRemoteEvidence(t *testing.T) {
	turn := batch(2)
	run := interruptedBatch(t, turn, "local", "remote")
	var checked int
	run.Reconcile = func(context.Context, string, engine.Node) (engine.Receipt, error) {
		checked++
		return engine.Receipt{Output: json.RawMessage("42")}, nil
	}
	for range 2 {
		if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, engine.ErrIndeterminate) || checked != 1 {
			t.Fatalf("refusal %v, checked %d", err, checked)
		}
	}
	tr, _ := engine.Inspect(load(t, run.History))
	if tr.Nodes[0].Status != engine.Dispatched || tr.Nodes[1].Status != "passed" {
		t.Fatalf("unexpected trace: %+v", tr)
	}
}

func TestRemoteRecoveryRequiresEvidence(t *testing.T) {
	turn := batch(1)
	turn.Commands[0].Recovery = "repeat"
	run := interruptedBatch(t, turn, "remote")
	var starts, acks atomic.Int32
	run.Steps["echo"] = func(context.Context, json.RawMessage) (engine.Result, error) {
		starts.Add(1)
		return engine.Result{Output: json.RawMessage("null")}, nil
	}
	for _, tc := range []struct {
		name, output string
		err, want    error
	}{
		{"no adapter", "", nil, engine.ErrIndeterminate},
		{"untrusted", "", engine.ErrIndeterminate, engine.ErrIndeterminate},
		{"contradictory", "{", engine.ErrOutcomeLost, engine.ErrIndeterminate},
		{"protocol", "{", nil, engine.ErrIndeterminate},
		{"verification", "42", nil, engine.ErrIndeterminate},
		{"conflict", "", engine.ErrConflict, engine.ErrConflict},
		{"canceled", "", context.Canceled, context.Canceled},
	} {
		if tc.name != "no adapter" {
			run.Reconcile = func(context.Context, string, engine.Node) (engine.Receipt, error) {
				return engine.Receipt{Output: json.RawMessage(tc.output), Committed: func() { acks.Add(1) }}, tc.err
			}
		}
		run.Verify = func(context.Context, string, json.RawMessage) error { return engine.ErrOutcomeLost }
		if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, tc.want) ||
			starts.Load() != 0 || acks.Load() != 0 || len(load(t, run.History)) != 3 {
			t.Fatalf("%s: %v, starts=%d, acks=%d", tc.name, err, starts.Load(), acks.Load())
		}
	}
}

func TestRecoveryBarrierBeforeContinuation(t *testing.T) {
	turn := batch(3)
	turn.Commands[0].Recovery = "repeat"
	run := interruptedBatch(t, turn, "local", "remote", "remote")
	// A crash after a partial delivery leaves a continuation which could
	// dispatch another unqueued effect, even with no scheduler on resume.
	run.Scheduler = nil
	if err := run.History.Append(t.Context(), run.ID, 3, engine.Event{
		Kind: engine.Completed, Results: []engine.Result{{Invocation: 3, Attempt: 1, Output: json.RawMessage("2")}},
	}); err != nil {
		t.Fatal(err)
	}
	var starts atomic.Int32
	run.Steps["echo"] = func(ctx context.Context, b json.RawMessage) (engine.Result, error) {
		events, err := run.History.Load(ctx, run.ID)
		if err != nil || len(events) < 6 || events[4].Kind != engine.Completed || events[4].Results[0].Invocation != 2 {
			t.Errorf("started before reconciliation: %+v %v", events, err)
		}
		starts.Add(1)
		return engine.Result{Output: b}, nil
	}
	run.Reconcile = func(context.Context, string, engine.Node) (engine.Receipt, error) {
		return engine.Receipt{Output: json.RawMessage("1")}, nil
	}
	for range 2 {
		var seen []engine.ID
		out, err := run.Execute(t.Context(), func(results []engine.Result) (engine.Turn, error) {
			if results == nil {
				return turn, nil
			}
			for _, r := range results {
				seen = append(seen, r.Invocation)
			}
			if slices.Equal(seen, []engine.ID{3, 2}) {
				next := batch(1)
				next.Commands[0].ID, next.Invocations[0].ID = 4, 4
				next.Invocations[0].Data = []engine.ID{2, 3}
				return next, nil
			}
			if len(seen) == 4 {
				return engine.Turn{Output: json.RawMessage("42")}, nil
			}
			return engine.Turn{}, nil
		})
		if err != nil || string(out) != "42" || starts.Load() != 2 {
			t.Fatalf("delivery %v: %s %v, starts %d", seen, out, err, starts.Load())
		}
		run.Steps, run.Reconcile = nil, nil
	}
	events := load(t, run.History)
	if !events[4].Joined {
		t.Fatal("recovered delivery group was not recorded")
	}
	events[3].Joined = true
	if _, err := engine.Inspect(events); err == nil {
		t.Fatal("accepted a delivery joined to an authorization")
	}
}

func TestRecoveryCannotRestoreMutableState(t *testing.T) {
	db := journal(t)
	run := scheduled(t, fault{History: db, after: engine.Dispatched}, "local")
	run.Scheduler = nil
	run.Scopes = map[string]func() *engine.Scope{"workspace": func() *engine.Scope {
		return &engine.Scope{Steps: engine.Registry{"workspace.exec": run.Steps["echo"]}, Close: func() error { return nil }}
	}}
	turn := engine.Turn{
		Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 1, Name: "build", Kind: "pipeline", Handler: "workspace"},
			{ID: 2, Name: "write", Kind: "step", Handler: "workspace.exec", Parent: 1},
			{ID: 3, Name: "echo", Kind: "step"},
		}},
		Commands: []engine.Command{
			{ID: 2, Input: json.RawMessage("null")},
			{ID: 3, Input: json.RawMessage("42"), Recovery: "repeat"},
		},
	}
	if _, err := run.Execute(t.Context(), once(turn)); !errors.Is(err, diskError) {
		t.Fatal(err)
	}
	if err := db.Append(t.Context(), run.ID, 2, engine.Event{
		Kind: engine.Completed, Results: []engine.Result{{Invocation: 2, Attempt: 1, Output: json.RawMessage("0")}},
	}); err != nil {
		t.Fatal(err)
	}
	run.History, run.Resume = db, true
	if _, err := run.Execute(t.Context(), once(turn)); err == nil || !strings.Contains(err.Error(), "lost its mutable state") || len(load(t, db)) != 3 {
		t.Fatalf("recovered after losing the workspace: %v", err)
	}
}

func TestCancelAtRecoveryFiringDrainsSibling(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := journal(t)
	run := scheduled(t, db, "local")
	run.Scheduler = nil
	turn := batch(2)
	turn.Commands[0].Recovery = "repeat"
	started := make(chan struct{})
	var calls atomic.Int32
	run.Steps["echo"] = func(ctx context.Context, b json.RawMessage) (engine.Result, error) {
		if string(b) == "1" {
			close(started)
			<-ctx.Done()
			return engine.Result{}, ctx.Err()
		}
		calls.Add(1)
		select {
		case <-started:
		case <-ctx.Done():
			return engine.Result{}, ctx.Err()
		}
		if _, err := db.Heartbeat(ctx, run.ID, nil); err != nil {
			t.Error(err)
		}
		if ok, err := db.RequestCancel(ctx, run.ID, 0); !ok || err != nil {
			t.Errorf("cancel: %v, %v", ok, err)
		}
		return engine.Result{}, engine.ErrOutcomeLost
	}
	if _, err := run.Execute(ctx, once(turn)); !errors.Is(err, engine.ErrCanceled) || calls.Load() != 1 {
		t.Fatalf("cancel won but recovery ran: %v, calls=%d", err, calls.Load())
	}
	events := load(t, db)
	last := events[len(events)-1]
	if len(events) != 4 || last.Kind != engine.Canceled || len(last.Results) != 1 || last.Results[0].Invocation != 2 {
		t.Fatalf("cancellation consumed the timer or lost a sibling: %+v", events)
	}
}

func TestRecoveryPolicyValidation(t *testing.T) {
	for _, tc := range []struct{ policy, kind, handler string }{
		{"retry", "step", "echo"},
		{"repeat", "timer", "sleep"},
		{"repeat", "signal", "message"},
		{"repeat", "step", "workspace.exec"},
		{"repeat", "step", "workspace.snapshot"},
		{"repeat", "step", "scoped"},
	} {
		t.Run(tc.handler, func(t *testing.T) {
			turn := batch(2)
			turn.Invocations[1] = engine.Invocation{ID: 2, Kind: tc.kind, Name: "named", Handler: tc.handler}
			turn.Commands[1].Recovery = tc.policy
			h := func(context.Context, json.RawMessage) (engine.Result, error) {
				t.Error("partially executed invalid batch")
				return engine.Result{Output: json.RawMessage("null")}, nil
			}
			run := engine.Run{Steps: engine.Registry{"echo": h, "workspace.exec": h, "workspace.snapshot": h}}
			if tc.handler == "scoped" {
				turn.Invocations[0] = engine.Invocation{ID: 1, Kind: "pipeline", Name: "builder", Handler: "scratch"}
				turn.Invocations[1].Parent = 1
				turn.Commands = turn.Commands[1:]
				run.Scopes = map[string]func() *engine.Scope{"scratch": func() *engine.Scope {
					t.Fatal("bound a scoped handler for recovery")
					return nil
				}}
			}
			if _, err := run.Execute(t.Context(), once(turn)); err == nil || !strings.Contains(err.Error(), "recovery") {
				t.Fatalf("bad recovery policy: %v", err)
			}
		})
	}
}
