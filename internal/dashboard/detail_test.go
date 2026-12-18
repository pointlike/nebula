package dashboard

import (
	"testing"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

func TestFollowWait(t *testing.T) {
	wait := func(id engine.ID, kind string, deadline int64) engine.Node {
		return engine.Node{Invocation: engine.Invocation{ID: id, Kind: kind}, Status: engine.Waiting, Deadline: deadline}
	}
	d := runs.Detail{Trace: engine.Trace{Status: engine.Waiting, Nodes: []engine.Node{
		wait(1, "timer", 10), wait(2, "signal", 20), wait(3, "signal", 10), wait(4, "step", 30), wait(5, "child", 0),
	}}}
	for _, tc := range []struct {
		reason string
		wake   int64
		want   engine.ID
	}{
		{engine.WaitReasonSignal, 10, 3},
		{engine.WaitReasonSleep, 10, 1},
		{engine.WaitReasonRetry, 30, 4},
		{engine.WaitReasonChild, engine.ChildWake, 5},
		{"run_group", 10, 0},
	} {
		d.Reason, d.WakeAt = tc.reason, tc.wake
		if got := summarize(&d).Active; got != tc.want {
			t.Errorf("%s: selected invocation %d, want %d", tc.reason, got, tc.want)
		}
	}
}
