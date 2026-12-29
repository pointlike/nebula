package runs_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/runs"
)

func service(t *testing.T) runs.Service {
	t.Helper()
	store, err := history.Open(t.Context(), filepath.Join(t.TempDir(), "history.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { store.Close() })
	return runs.Service{Store: store}
}

func TestCollectPipelineScope(t *testing.T) {
	child := engine.ChildID("root", 1)
	scan := func(visit func(runs.Summary) bool) error {
		for _, row := range []runs.Summary{
			{Project: "p", Pipeline: "ci", ID: child, Revision: "RÉV", Source: "child", StartedAt: 2},
			{Project: "p", Pipeline: "ci", ID: "isolated", Revision: "RÉV", Source: "manual", Diagnostic: true, StartedAt: 1},
			{Project: "p", Pipeline: "ci", ID: "root", Revision: "RÉV", Source: "manual", StartedAt: 1},
		} {
			if !visit(row) {
				break
			}
		}
		return nil
	}
	q := runs.PageQuery{Limit: 1, Scope: &runs.Scope{Pipelines: []string{"p/ci"}}}
	page, err := q.Collect(scan)
	if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != child || page.Runs[0].Source != "" || page.Next == nil {
		t.Fatalf("general page: %+v, %v", page, err)
	}
	for _, search := range []string{"MaNuAl", "rév"} {
		q.Search = search
		if got, err := q.Collect(scan); err != nil || len(got.Runs) != 0 {
			t.Fatalf("broad search for %q: %+v, %v", search, got, err)
		}
		scoped := q
		scoped.Project, scoped.Pipeline = "p", "ci"
		got, err := scoped.Collect(scan)
		if err != nil || len(got.Runs) != 1 || got.Runs[0].ID != "root" || got.Runs[0].Source != "manual" || got.Next != nil {
			t.Fatalf("pipeline search for %q: %+v, %v", search, got, err)
		}
	}
	q = runs.PageQuery{History: true, Project: "p", Pipeline: "ci", Scope: q.Scope, Limit: 1,
		Source: "child", Revision: "ré", Since: 2}
	got, err := q.Collect(scan)
	if err != nil || len(got.Runs) != 1 || got.Runs[0].ID != child || got.Runs[0].Source != "" || got.Next != nil {
		t.Fatalf("child in history: %+v, %v", got, err)
	}
	for _, change := range []func(*runs.PageQuery){
		func(q *runs.PageQuery) { q.Source = "manual" },
		func(q *runs.PageQuery) { q.Revision = "év" },
		func(q *runs.PageQuery) { q.Since++ },
		func(q *runs.PageQuery) { q.Search = "rév" },
		func(q *runs.PageQuery) { q.Scope = &runs.Scope{} },
	} {
		filter := q
		change(&filter)
		if got, err := filter.Collect(scan); err != nil || len(got.Runs) != 0 {
			t.Errorf("%+v: %+v, %v", filter, got, err)
		}
	}
}

func TestBoundedCaptureAndReplay(t *testing.T) {
	s := service(t)
	var terminal strings.Builder
	const text = "captured\n"
	long := strings.Repeat("x", 1<<20)
	input := json.RawMessage(`"` + long + `"`)
	run := engine.Run{ID: "log", Definition: "v1", Steps: engine.Registry{
		"log": engine.Step(func(ctx context.Context, value string) (string, error) {
			out := engine.LogWriter(ctx, "stderr", &terminal)
			io.WriteString(out, text)
			io.WriteString(out, value)
			return value, nil
		}),
	}}
	for _, resume := range []bool{false, true} {
		run.Resume = resume
		ctx, flush := s.Record(t.Context(), &run)
		got, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
			if results != nil {
				return engine.Turn{Output: results[0].Output}, nil
			}
			return engine.Turn{
				Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: 1, Name: "log", Kind: "step"}}},
				Commands: []engine.Command{{ID: 1, Input: input}},
			}, nil
		})
		if err := flush(); err != nil {
			t.Fatal(err)
		}
		if err != nil || string(got) != string(input) {
			t.Fatalf("resume=%t: invalid result (%d bytes): %v", resume, len(got), err)
		}
	}
	if terminal.String() != text+long {
		t.Fatal("terminal output was truncated or repeated")
	}
	detail, err := s.Inspect(t.Context(), run.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	v := detail.Values[1]
	if v.Input != nil || v.InputHash == "" || v.Output != nil || v.Size != len(input) {
		t.Fatalf("unexpected payload preview: %+v", v)
	}
	page, err := s.Store.Logs(t.Context(), run.ID, 0)
	if err != nil || len(page.Logs) != 3 || page.Logs[0].Stream != "stderr" ||
		page.Logs[2].Stream != "system" || len(page.Logs[1].Text) != len(long)-len(text) {
		t.Fatalf("captured %d records: %v", len(page.Logs), err)
	}
	if more, err := s.Store.Logs(t.Context(), run.ID, page.Cursor); err != nil || len(more.Logs) != 0 {
		t.Fatalf("expected no duplicate logs: %v", err)
	}
}

func TestFailedAndInterruptedRuns(t *testing.T) {
	s := service(t)
	ctx := t.Context()
	for id, events := range map[string][]engine.Event{
		"failure": {{Kind: engine.Started, At: 1}, {Kind: engine.Finished, At: 1, Failure: "failed"}},
		"stalled": {{Kind: engine.Started, At: 2}},
	} {
		for i, e := range events {
			if err := s.Store.Append(ctx, id, i, e); err != nil {
				t.Fatal(err)
			}
		}
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 2 || list[0].Status != "interrupted" || list[1].Status != "failed" {
		t.Fatalf("summaries: %+v, %v", list, err)
	}
	for _, run := range list {
		detail, err := s.Inspect(ctx, run.ID, false)
		if err != nil || detail.Status != run.Status || detail.DurationUs != 0 {
			t.Fatalf("detail: %+v, %v", detail, err)
		}
	}
}

func TestInspectWindowValidatesOffPageResults(t *testing.T) {
	s := service(t)
	ctx := t.Context()
	dispatch := func(id engine.ID, at int64) engine.Event {
		return engine.Event{Kind: engine.Dispatched, At: at,
			Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: id, Kind: "step", Name: "compile"}}},
			Attempts: []engine.Attempt{{Invocation: id, Number: 1}}}
	}
	complete := func(id engine.ID, start, end int64) engine.Event {
		return engine.Event{Kind: engine.Completed, At: end, Results: []engine.Result{{
			Invocation: id, Attempt: 1, Output: json.RawMessage("true"),
			Timing: &engine.Timing{StartedAt: start, EndedAt: end},
		}}}
	}
	for i, e := range []engine.Event{
		{Kind: engine.Started, At: 1},
		dispatch(1, 2), complete(1, 3, 5),
		dispatch(2, 6), complete(2, 7, 10),
	} {
		if err := s.Store.Append(ctx, "run", i, e); err != nil {
			t.Fatal(err)
		}
	}
	d, err := s.InspectWindow(ctx, "run", 1, 1)
	if err != nil || d.Version != 5 || len(d.Nodes) != 2 || len(d.Values) != 1 || string(d.Values[2].Output) != "true" ||
		d.Measure(time.Now()) != (runs.WallTime{QueueUs: 2, ExecutionUs: 5}) {
		t.Fatalf("deep inspection: %+v, %v", d, err)
	}
	if err := s.Store.Append(ctx, "run", d.Version, complete(1, 11, 12)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.InspectWindow(ctx, "run", 1, 1); err == nil || !strings.Contains(err.Error(), "event 6: unexpected result for invocation 1") {
		t.Fatalf("off-page duplicate: %v", err)
	}
}

// Simulate the dashboard requesting cancellation as soon as the follow-up
// starts. The original, still-running sibling must survive the first commit
// in the live progress snapshot.
type cancelAtFollow struct {
	runs.Store
	progress []runs.Progress
}

func (s *cancelAtFollow) Heartbeat(_ context.Context, _ string, progress []runs.Progress) (bool, error) {
	for _, p := range progress {
		if p.ID == 3 && p.Status == "running" {
			s.progress = progress
			return true, nil
		}
	}
	return false, nil
}

func TestPartialCompletionProgressAndCancellation(t *testing.T) {
	s := service(t)
	monitor := &cancelAtFollow{Store: s.Store}
	s.Store = monitor
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	started := make(chan struct{})
	run := engine.Run{ID: "overlap", Definition: "v1", Parallelism: 2, Steps: engine.Registry{
		"work": engine.Step(func(ctx context.Context, i int) (int, error) {
			switch i {
			case 1:
				for n := range 10000 {
					engine.ReportProgress(ctx, engine.Progress{Completed: int64(n), Total: 10000, Unit: "files"})
				}
				close(started)
			case 2:
				select {
				case <-started:
					return i, nil
				case <-ctx.Done():
				}
			case 4:
				t.Error("queued work started")
			}
			<-ctx.Done()
			return 0, ctx.Err()
		}),
	}}
	execution, flush, progress := s.RecordLive(ctx, &run)
	s.Progress = func(string) []runs.Progress { return progress.Snapshot() }
	_, err := run.Execute(execution, func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return engine.Turn{
				Changes: engine.Changes{Invocations: []engine.Invocation{
					{ID: 1, Name: "work", Kind: "step"}, {ID: 2, Name: "work", Kind: "step"},
					{ID: 3, Name: "work", Kind: "step", Data: []engine.ID{2}},
					{ID: 4, Name: "work", Kind: "step", Data: []engine.ID{2}},
				}},
				Commands: []engine.Command{{ID: 1, Input: json.RawMessage("1")}, {ID: 2, Input: json.RawMessage("2")}},
			}, nil
		}
		// The monitor never writes a heartbeat. The local observation must
		// still identify the executing sibling and its actual start time.
		d, err := s.Inspect(ctx, run.ID, false)
		if err != nil || d.Executing != 1 || d.Nodes[0].Status != "running" ||
			d.Nodes[0].Timing == nil || d.Nodes[0].StartedAt == 0 || d.Nodes[1].Status != "passed" {
			t.Errorf("before heartbeat: %+v %v", d, err)
		}
		return engine.Turn{Commands: []engine.Command{
			{ID: 3, Input: json.RawMessage("3")}, {ID: 4, Input: json.RawMessage("4")},
		}}, nil
	})
	if flushErr := flush(); flushErr != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("execute: %v; flush: %v", err, flushErr)
	}
	live := make(map[engine.ID]string)
	for _, p := range monitor.progress {
		live[p.ID] = p.Status
		if p.ID == 1 && (p.Sample == nil || p.Sample.Completed != 9999 || p.Sample.Unit != "files") {
			t.Errorf("missing latest measurement at heartbeat: %+v", p.Sample)
		}
	}
	if len(live) != 2 || live[1] != "running" || live[3] != "running" {
		t.Fatalf("progress after partial completion: %+v", live)
	}
	detail, err := s.Inspect(ctx, run.ID, true)
	if err != nil {
		t.Fatal(err)
	}
	if detail.Status != "canceled" || detail.Nodes[0].Status != "canceled" || detail.Nodes[1].Status != "passed" ||
		detail.Nodes[2].Status != "canceled" || detail.Nodes[3].Status != "canceled" || detail.Nodes[3].Timing != nil ||
		string(detail.Values[2].Output) != "2" {
		t.Fatalf("canceled trace: %+v", detail)
	}
}

func TestProgressSnapshotAndRetry(t *testing.T) {
	s := service(t)
	run := engine.Run{ID: "retry", Definition: "v1", Steps: engine.Registry{}}
	var reports int
	run.OnProgress = func(string, int, engine.Progress) { reports++ }
	ctx, flush, current := s.RecordLive(t.Context(), &run)
	snapshot := current.Snapshot
	live := s
	live.Progress = func(string) []runs.Progress { return snapshot() }
	var prior context.Context
	run.Steps["copy"] = engine.Step(func(ctx context.Context, _ any) (int, error) {
		if prior == nil {
			prior = ctx
			engine.ReportProgress(ctx, engine.Progress{Total: 7})
			first := snapshot()
			engine.ReportProgress(ctx, engine.Progress{Completed: 3, Total: 7})
			if p, start := current.Attempt(1, 1); p.Completed != 3 || start <= 0 || p.At < start {
				t.Errorf("missing active attempt measurement: %+v at %d", p, start)
			}
			if len(first) != 1 || first[0].Sample == nil || first[0].Sample.Completed != 0 {
				t.Errorf("report mutated an earlier snapshot: %+v", first)
			}
			if _, err := s.Store.Heartbeat(ctx, run.ID, first); err != nil {
				return 0, err
			}
			d, err := s.Inspect(ctx, run.ID, false)
			if err != nil || d.Nodes[0].Progress == nil || d.Nodes[0].Progress.Completed != 0 {
				t.Errorf("persisted progress: %+v %v", d, err)
			}
			d, err = live.Inspect(ctx, run.ID, false)
			if err != nil || d.Nodes[0].Progress == nil || d.Nodes[0].Progress.Completed != 3 {
				t.Errorf("old heartbeat overwrote local progress: %+v %v", d, err)
			}
			return 0, errors.New("retry")
		}
		engine.ReportProgress(prior, engine.Progress{Completed: 6, Total: 7})
		if _, start := current.Attempt(1, 1); start != 0 {
			t.Error("prior attempt still predicts a slot release")
		}
		engine.ReportProgress(ctx, engine.Progress{Completed: 1, Total: 1, Unit: "private\ntext"})
		engine.ReportProgress(ctx, engine.Progress{Completed: 1, Total: 1 << 53})
		for _, reader := range []runs.Service{s, live} {
			d, err := reader.Inspect(ctx, run.ID, false)
			if err != nil || d.Nodes[0].Attempts != 2 || d.Nodes[0].Progress != nil {
				t.Errorf("retry inherited stale or invalid progress: %+v %v", d, err)
			}
		}
		return 42, nil
	})
	out, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
		if results != nil {
			return engine.Turn{Output: results[0].Output}, nil
		}
		return engine.Turn{
			Changes:  engine.Changes{Invocations: []engine.Invocation{{ID: 1, Kind: "step", Name: "copy"}}},
			Commands: []engine.Command{{ID: 1, Input: json.RawMessage("null"), Retry: &engine.Retry{Attempts: 2}}},
		}, nil
	})
	if flushErr := flush(); err != nil || flushErr != nil || string(out) != "42" || reports != 2 || len(snapshot()) != 0 {
		t.Fatalf("out=%s err=%v flush=%v reports=%d snapshot=%+v", out, err, flushErr, reports, snapshot())
	}
	d, err := live.Inspect(t.Context(), run.ID, false)
	if err != nil || d.Nodes[0].Progress != nil || d.Nodes[0].Status != "passed" {
		t.Fatalf("terminal inspection: %+v %v", d, err)
	}
}
