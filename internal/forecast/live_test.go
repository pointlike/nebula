package forecast

import (
	"context"
	"encoding/json"
	"testing"

	"nebula/internal/engine"
	"nebula/internal/insights"
	"nebula/internal/runs"
)

// Each pair gives measured work and (when available) wall time through
// run end. Train through the public projection boundary.
type liveStats struct {
	wall  []int64
	steps map[string][2]int64
}

func (s liveStats) ScanStats(_ context.Context, q insights.Query, visit func(insights.Projection)) error {
	delay := int64(50)
	steps := make(map[string]*insights.Distribution)
	for name, times := range s.steps {
		steps[name] = &insights.Distribution{
			Counters: insights.Counters{Count: 1, Passed: 1}, Durations: []int64{times[0]}, TailUs: times[1],
		}
	}
	for i, wall := range s.wall {
		visit(insights.Projection{
			Run: insights.Run{Identity: insights.Identity{Pipeline: q.Pipeline}, Status: "passed",
				StartedAt: int64(len(s.wall)-i) * 1000, DurationUs: wall},
			StartDelayUs: &delay, Steps: steps,
		})
	}
	return nil
}

func (s liveStats) profile(t testing.TB) *Profile {
	t.Helper()
	if s.wall == nil {
		s.wall = []int64{200, 200, 200, 200}
	}
	p, err := New(s).Profile(t.Context(), insights.Identity{Pipeline: "test"})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLiveStageAcrossPipelineAndJoin(t *testing.T) {
	profile := liveStats{steps: map[string][2]int64{
		"bu~1ild/~0/a": {30, 100}, "bu~1ild/~0/b": {50, 100},
		"bu~1ild/~0/report": {20, 0}, "bu~1ild/publish": {10, 0},
	}}.profile(t)
	// publish observes the exit of a nested pipeline whose body is declared
	// later. a and b overlap, then report and publish execute serially.
	d := runs.Detail{Trace: engine.Trace{Status: "running", StartedAt: 10, Nodes: []engine.Node{
		{Invocation: engine.Invocation{ID: 1, Kind: "pipeline", Name: "bu/ild"}, Status: "pending"},
		{Invocation: engine.Invocation{ID: 2, Kind: "pipeline", Name: "~", Parent: 1}, Status: "pending"},
		{Invocation: engine.Invocation{ID: 3, Kind: "step", Name: "publish", Parent: 1, Data: []engine.ID{2}}, Status: "pending"},
		{Invocation: engine.Invocation{ID: 4, Kind: "step", Name: "a", Parent: 2}, Status: "running", Timing: &engine.Timing{StartedAt: 100}},
		{Invocation: engine.Invocation{ID: 5, Kind: "step", Name: "b", Parent: 2}, Status: "running", Timing: &engine.Timing{StartedAt: 100}},
		{Invocation: engine.Invocation{ID: 6, Kind: "join", Parent: 2, Control: []engine.ID{4, 5}}, Status: "pending"},
		{Invocation: engine.Invocation{ID: 7, Kind: "step", Name: "report", Parent: 2, Control: []engine.ID{6}}, Status: "pending"},
	}}}
	p := Live(profile, &d, 110, Hints{Deadline: 155})
	// The observed stage includes another 20us after the visible graph.
	if p.AtRisk || p.Source != "stage" || p.RemainingUs != 90 || p.TypicalUs != 200 ||
		len(p.Steps) != 4 || p.Steps[7].RemainingUs != 60 || p.Steps[3].RemainingUs != 70 {
		t.Fatalf("stage forecast: %+v", p)
	}
	// a now takes 80us. Keep just the unobserved 20us, not all of
	// b's parallel time or the already visible report/publish.
	d.Nodes[3].Progress = &engine.Progress{Completed: 1, Total: 9, At: 110}
	p = Live(profile, &d, 110, Hints{Deadline: 155})
	if !p.AtRisk || p.Source != "progress" || p.RemainingUs != 130 || p.Steps[3].RemainingUs != 110 {
		t.Fatalf("rate-adjusted stage: %+v", p)
	}
	// A settled race does not gate the consumer on its last straggler.
	d.Nodes[1].Status = "passed"
	p = Live(profile, &d, 110, Hints{})
	if p.Steps[3].RemainingUs != 10 {
		t.Fatalf("late branch delayed publish: %+v", p)
	}
}

func TestStandaloneDispatchBetweenHeartbeats(t *testing.T) {
	d := runs.Detail{Execution: runs.Execution{Phase: "waiting", Reason: "capacity", Queued: 1},
		Trace: engine.Trace{Status: "running", StartedAt: 10, Nodes: []engine.Node{
			{Invocation: engine.Invocation{ID: 1, Kind: "pipeline"}, Status: "pending",
				Progress: &engine.Progress{Completed: 1, Total: 3, At: 60}},
			{Invocation: engine.Invocation{ID: 2, Kind: "step", Parent: 1}, Status: engine.Dispatched},
		}}}
	var observer Observer
	if p := observer.Predict(t.Context(), "a", &d, 70, nil); p.Source != "progress" || p.RemainingUs != 90 || d.Reason != "capacity" {
		t.Fatalf("last measured rate: %+v", p)
	}
	observer.Hints = func(context.Context, string, runs.Execution) Hints { return Hints{} }
	if p := observer.Predict(t.Context(), "a", &d, 70, nil); p.RemainingUs != 0 || p.Reason != "queue" {
		t.Fatalf("real scheduler blocker: %+v", p)
	}
}

func TestLiveProgressIsAttemptLocal(t *testing.T) {
	d := runs.Detail{Trace: engine.Trace{Status: "running", StartedAt: 10, Nodes: []engine.Node{
		{Invocation: engine.Invocation{ID: 1, Kind: "pipeline"}, Status: "pending",
			Progress: &engine.Progress{Completed: 1, Total: 3, At: 60}},
		{Invocation: engine.Invocation{ID: 2, Parent: 1, Kind: "step"}, Status: "running", Attempts: 2,
			Timing: &engine.Timing{StartedAt: 40}, Progress: &engine.Progress{Completed: 2, Total: 8, At: 60},
			History: []engine.AttemptDetail{{Number: 1, Status: "failed", Timing: &engine.Timing{StartedAt: 15, EndedAt: 30}}}},
	}}}
	before, _ := json.Marshal(d)
	p := Live(nil, &d, 70, Hints{Deadline: 125})
	after, _ := json.Marshal(d)
	if string(before) != string(after) || p.AtRisk || p.At != 70 || p.Source != "progress" ||
		p.RemainingUs != 90 || p.Steps[2].RemainingUs != 50 || p.Steps[1].RemainingUs != 90 {
		t.Fatalf("attempt and pipeline clocks: %+v", p)
	}
	d.Nodes[0].Progress = nil
	for _, report := range []engine.Progress{
		{Completed: 1, Total: 10, At: 30}, // old attempt
		{Completed: 1, Total: 10, At: 71}, // future report
		{Completed: 1, Total: 2, At: 45},  // projection already exhausted
		{Completed: 0, Total: 5, At: 65},
		{Completed: 5, Total: 5, At: 65},
		{Completed: 1, Total: 1<<53 - 1, At: 60},
	} {
		d.Nodes[1].Progress = &report
		if got := Live(nil, &d, 70, Hints{}); got.RemainingUs != 0 || len(got.Steps) != 0 {
			t.Errorf("used invalid sample %+v: %+v", report, got)
		}
	}
}

func TestLiveWaitsAndTurnDeadline(t *testing.T) {
	profile := liveStats{steps: map[string][2]int64{"job": {40, 80}}}.profile(t)
	d := runs.Detail{Trace: engine.Trace{Status: engine.Waiting, StartedAt: 10, WakeAt: 120, Nodes: []engine.Node{
		{Invocation: engine.Invocation{ID: 1, Kind: "step", Name: "job"}, Status: engine.Waiting, Deadline: 120,
			Timing: &engine.Timing{StartedAt: 10, EndedAt: 95}, Progress: &engine.Progress{Completed: 1, Total: 9, At: 80}},
		{Invocation: engine.Invocation{ID: 2, Kind: "timer"}, Status: engine.Waiting, Deadline: 170},
		{Invocation: engine.Invocation{ID: 3, Kind: "child"}, Status: engine.Waiting, ChildID: "child"},
	}}}
	hints := Hints{Deadline: 105, Children: map[string]int64{"child": 90}}
	p := Live(profile, &d, 100, hints)
	if p.Source != "retry" || p.RemainingUs != 100 || p.AtRisk || p.Deadline != 0 ||
		p.Steps[1].RemainingUs != 60 || p.Steps[2].RemainingUs != 70 || p.Steps[3].RemainingUs != 90 {
		t.Fatalf("retry, timer, child: %+v", p)
	}
	if p := Live(profile, &d, 100, Hints{}); p.RemainingUs != 0 || p.Reason != "child" {
		t.Fatalf("unresolved child: %+v", p)
	}
	d.Status = "running"
	d.Nodes[0].Status, d.Nodes[0].Timing = "running", &engine.Timing{StartedAt: 95}
	hints.Deadline = 150
	if p := Live(profile, &d, 100, hints); p.Source != "child" || p.RemainingUs != 90 || p.AtRisk {
		t.Fatalf("future waits charged to current turn: %+v", p)
	}
	d.Nodes = append(d.Nodes, engine.Node{Invocation: engine.Invocation{ID: 4, Kind: "signal"}, Status: engine.Waiting, Deadline: 110})
	p = Live(profile, &d, 100, hints)
	if p.Reason != "signal" || p.RemainingUs != 0 || p.Steps[4].RemainingUs != 0 || p.Steps[1].RemainingUs != 35 {
		t.Fatalf("signal mixed with active work: %+v", p)
	}
}

func TestLiveQueueAndHistory(t *testing.T) {
	profile := liveStats{wall: []int64{60, 70, 80, 140, 180, 240}}.profile(t)
	d := runs.Detail{Trace: engine.Trace{Status: "running", StartedAt: 10}}
	if p := Live(profile, &d, 110, Hints{}); p.RemainingUs != 80 || p.Source != "history" || p.Slow {
		t.Fatalf("conditional on still executing: %+v", p)
	}
	if p := Live(profile, &d, 300, Hints{}); !p.Slow || p.RemainingUs != 0 {
		t.Fatalf("past observed durations: %+v", p)
	}
	d.Execution = runs.Execution{Phase: "queued", Reason: "capacity", Queued: 1}
	d.Nodes = []engine.Node{{Invocation: engine.Invocation{ID: 1, Kind: "step"}, Status: engine.Ready, Attempts: 1}}
	hints := Hints{Starts: map[engine.ID]Start{1: {Attempt: 1, StartUs: 30}}}
	if p := Live(profile, &d, 110, hints); p.QueueUs != 30 || p.Source != "queue" || p.RemainingUs != 90 {
		t.Fatalf("replace typical startup, 110-50+30: %+v", p)
	}
	if p := Live(profile, &d, 110, Hints{}); p.RemainingUs != 0 || p.Reason != "queue" {
		t.Fatalf("unknown queue delay: %+v", p)
	}
	if p := Live(nil, &d, 110, hints); p.QueueUs != 30 || p.RemainingUs != 0 {
		t.Fatalf("queue hint alone cannot predict completion: %+v", p)
	}
	for _, reason := range []string{"queue_paused", "no_agent", "draining", "resources", "run_group", "agents_disabled"} {
		d.Reason = reason
		if p := Live(profile, &d, 110, hints); p.QueueUs != 0 || p.RemainingUs != 0 || p.Reason != "blocked" {
			t.Errorf("blocked %s: %+v", reason, p)
		}
	}
	for _, status := range []string{"interrupted", "failed", "passed", engine.Canceled} {
		d.Status = status
		if p := Live(profile, &d, 110, hints); p != nil {
			t.Errorf("stale live state for %s: %+v", status, p)
		}
	}
}

func TestLiveQueueUsesIndividualStarts(t *testing.T) {
	profile := liveStats{steps: map[string][2]int64{"job": {40, 0}}}.profile(t)
	d := runs.Detail{Trace: engine.Trace{Status: "running", StartedAt: 10}, Execution: runs.Execution{Reason: "capacity", Queued: 3}}
	for id := engine.ID(1); id <= 3; id++ {
		d.Nodes = append(d.Nodes, engine.Node{Invocation: engine.Invocation{ID: id, Kind: "step", Name: "job"}, Status: engine.Ready, Attempts: 2})
	}
	hints := Hints{Starts: map[engine.ID]Start{
		1: {Attempt: 2, StartUs: 30}, 2: {Attempt: 2, StartUs: 210}, 3: {Attempt: 1, StartUs: 5},
	}}
	p := Live(profile, &d, 110, hints)
	if p.QueueUs != 30 || p.Steps[1].RemainingUs != 70 || p.Steps[2].StartUs != 210 || p.Steps[2].RemainingUs != 250 ||
		p.Steps[3].RemainingUs != 0 || p.RemainingUs != 250 {
		t.Fatalf("reused a sibling's start or timed a stale attempt: %+v", p)
	}
}

func TestLivePartialAndBlockedBranches(t *testing.T) {
	d := runs.Detail{Trace: engine.Trace{Status: "running", StartedAt: 10, Nodes: []engine.Node{
		{Invocation: engine.Invocation{ID: 1, Kind: "pipeline", Name: "root"}, Status: "pending"},
		{Invocation: engine.Invocation{ID: 2, Kind: "timer", Parent: 1}, Status: engine.Waiting, Deadline: 200},
		{Invocation: engine.Invocation{ID: 3, Kind: "step", Parent: 1, Name: "next", Control: []engine.ID{2}}, Status: "pending"},
	}}}
	p := Live(nil, &d, 100, Hints{})
	if p.RemainingUs != 100 || p.Source != "timer" || p.Reason != "partial" || p.Confidence != "low" {
		t.Fatalf("known work only: %+v", p)
	}
	profile := liveStats{steps: map[string][2]int64{"root/next": {40, 0}}}.profile(t)
	p = Live(profile, &d, 100, Hints{})
	if p.RemainingUs != 140 || p.Source != "stage" || p.Steps[3].RemainingUs != 140 {
		t.Fatalf("work after sleep: %+v", p)
	}
	d.Nodes[0].Progress = &engine.Progress{At: 90, Completed: 1, Total: 3}
	d.Nodes[1].Kind = "signal"
	p = Live(profile, &d, 100, Hints{})
	if p.Reason != "signal" || p.RemainingUs != 0 || p.Steps[1].RemainingUs != 0 || p.Steps[3].RemainingUs != 0 {
		t.Fatalf("projected through signal: %+v", p)
	}
}

func liveFanOut(total, active int) runs.Detail {
	d := runs.Detail{Trace: engine.Trace{Status: "running", StartedAt: 10, Nodes: make([]engine.Node, total+1)}}
	d.Nodes[0] = engine.Node{Invocation: engine.Invocation{ID: 1, Kind: "pipeline", Name: "build"}, Status: "pending"}
	for i := 1; i < len(d.Nodes); i++ {
		n := &d.Nodes[i]
		n.Invocation = engine.Invocation{ID: engine.ID(i + 1), Kind: "step", Name: "test", Parent: 1}
		n.Status = "passed"
		if i >= len(d.Nodes)-active {
			n.Status, n.Timing = "running", &engine.Timing{StartedAt: 100}
		}
	}
	return d
}

func TestLiveStepWindow(t *testing.T) {
	profile := liveStats{steps: map[string][2]int64{"build/test": {40, 0}}}.profile(t)
	d := liveFanOut(1000, 1000)
	// Only the first (hidden) sibling is at risk. Adjacent steps in the
	// window share a history, but not necessarily a start time.
	d.Nodes[1].Progress = &engine.Progress{At: 110, Completed: 1, Total: 21}
	d.Nodes[400].Timing.StartedAt = 95
	hints := Hints{Offset: 400, Deadline: 160}
	all := Live(profile, &d, 110, hints)
	hints.Limit = 200
	page := Live(profile, &d, 110, hints)
	if len(all.Steps) != 1000 || len(page.Steps) != 200 || !page.AtRisk || page.Estimate != all.Estimate ||
		page.Steps[401].RemainingUs != 25 || page.Steps[402].RemainingUs != 30 {
		t.Fatalf("full=%+v window=%+v steps=%d", all.Estimate, page.Estimate, len(page.Steps))
	}
	for id, step := range page.Steps {
		if id <= 400 || id > 600 || step != all.Steps[id] {
			t.Fatalf("unexpected step %d: %+v", id, step)
		}
	}
	hints.Offset = len(d.Nodes)
	if empty := Live(profile, &d, 110, hints); empty.Steps != nil || empty.Estimate != all.Estimate {
		t.Fatalf("empty window: %+v", empty)
	}
	sparse := Live(profile, &d, 110, Hints{Only: map[engine.ID]bool{401: true, 998: true}})
	if len(sparse.Steps) != 2 || sparse.Steps[998] != all.Steps[998] || sparse.Estimate != all.Estimate {
		t.Fatalf("sparse selection lost a dependency: %+v", sparse)
	}
}

func BenchmarkLiveFanOut(b *testing.B) {
	profile := liveStats{steps: map[string][2]int64{"build/test": {40, 0}}}.profile(b)
	for _, tc := range []struct {
		name                       string
		total, active, limit, want int
	}{
		{"mostly_settled", 10000, 100, 0, 100},
		{"active_all", 1000, 1000, 0, 1000},
		{"active_window", 1000, 1000, 200, 200},
	} {
		b.Run(tc.name, func(b *testing.B) {
			d := liveFanOut(tc.total, tc.active)
			b.ReportAllocs()
			for b.Loop() {
				p := Live(profile, &d, 110, Hints{Offset: 400, Limit: tc.limit})
				if len(p.Steps) != tc.want {
					b.Fatal("missing active steps")
				}
			}
		})
	}
}
