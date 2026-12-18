package runs_test

import (
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

func TestWallTimeAcrossFanOutAndRetry(t *testing.T) {
	step := engine.Invocation{Kind: "step"}
	retry := &engine.Timing{StartedAt: 60, EndedAt: 70}
	d := runs.Detail{Trace: engine.Trace{Status: "running", StartedAt: 1, Nodes: []engine.Node{
		{Invocation: step, QueuedAt: 5, Timing: &engine.Timing{StartedAt: 10, EndedAt: 30}},
		{Invocation: step, QueuedAt: 5, Timing: &engine.Timing{StartedAt: 20, EndedAt: 35}},
		{Invocation: step, Attempts: 3, QueuedAt: 55, Timing: retry, History: []engine.AttemptDetail{
			{Number: 1, QueuedAt: 6, Status: "interrupted"},
			{Number: 2, QueuedAt: 25, Timing: &engine.Timing{StartedAt: 40, EndedAt: 45}},
			{Number: 3, QueuedAt: 55, Timing: retry},
		}},
		{Invocation: engine.Invocation{Kind: "timer"}, Timing: &engine.Timing{StartedAt: 1, EndedAt: 90}},
		{Invocation: step, QueuedAt: 80, Status: engine.Ready},
		{Invocation: step, QueuedAt: 2, Status: "passed", CompletedAttempts: 1},
	}}, Execution: runs.Execution{Phase: "waiting", Queued: 1}}
	// Execution [10,35), [40,45), [60,70). Only [5,10), [35,40),
	// [55,60) and [80,90) are queue-only; the rest is neither.
	if got := d.Measure(time.UnixMicro(90)); got != (runs.WallTime{QueueUs: 25, ExecutionUs: 40, TimingAt: 90}) {
		t.Fatal(got)
	}
	d.Status, d.EndedAt = "canceled", 95
	if got := d.Measure(time.UnixMicro(100)); got != (runs.WallTime{QueueUs: 30, ExecutionUs: 40}) {
		t.Fatal(got)
	}
}

func TestAuthorizationAloneDoesNotCountAsExecution(t *testing.T) {
	step := engine.Invocation{Kind: "step"}
	d := runs.Detail{Trace: engine.Trace{Status: "running", Nodes: []engine.Node{
		{Invocation: step, QueuedAt: 1, Status: engine.Dispatched, AuthorizedAt: 5},
		{Invocation: step, QueuedAt: 8, Status: "running", Timing: &engine.Timing{StartedAt: 12}},
	}}, Execution: runs.Execution{Phase: "running", Executing: 1, Queued: 1}}
	if got := d.Measure(time.UnixMicro(20)); got != (runs.WallTime{QueueUs: 11, ExecutionUs: 8, TimingAt: 20}) {
		t.Fatal(got)
	}
}
