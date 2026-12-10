package runs_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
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

func TestLegacyAndInterruptedRuns(t *testing.T) {
	s := service(t)
	ctx := t.Context()
	for id, events := range map[string][]engine.Event{
		"old":     {{Kind: engine.Started}, {Kind: engine.Finished, Failure: "failed"}},
		"stalled": {{Kind: engine.Started, At: 1}},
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
	execution, flush := s.Record(ctx, &run)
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

func TestLegacyPositionalResults(t *testing.T) {
	s := service(t)
	ctx := t.Context()
	digest := func(text string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(text))) }
	turn := engine.Turn{
		Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 1, Name: "first", Kind: "step"}, {ID: 2, Name: "second", Kind: "step"},
		}},
		Commands: []engine.Command{{ID: 2, Input: json.RawMessage("20")}, {ID: 1, Input: json.RawMessage("10")}},
	}
	// The old engine used dispatch order (not invocation order) and wrote
	// neither result IDs nor delivery metadata.
	events := []engine.Event{
		{Kind: engine.Started, Definition: "old"},
		{Kind: engine.Dispatched, Changes: turn.Changes, Attempts: []engine.Attempt{
			{Invocation: 2, Number: 1, InputHash: digest("20")},
			{Invocation: 1, Number: 1, InputHash: digest("10")},
		}},
		{Kind: engine.Completed, Results: []engine.Result{{Output: json.RawMessage("21")}, {Output: json.RawMessage("11")}}},
		{Kind: engine.Finished, OutputHash: digest("21")},
	}
	run := engine.Run{ID: "legacy", History: s.Store, Resume: true, Definition: "old"}
	for i, e := range events {
		if err := s.Store.Append(ctx, run.ID, i, e); err != nil {
			t.Fatal(err)
		}
	}
	_, err := run.Execute(ctx, func(results []engine.Result) (engine.Turn, error) {
		if results == nil {
			return turn, nil
		}
		if len(results) != 2 || results[0].Invocation != 2 || results[1].Invocation != 1 {
			t.Fatalf("unexpected delivery: %+v", results)
		}
		return engine.Turn{Output: results[0].Output}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	detail, err := s.Inspect(ctx, run.ID, true)
	if err != nil || detail.Status != "passed" || string(detail.Values[1].Output) != "11" || string(detail.Values[2].Output) != "21" {
		t.Fatalf("inspect: %+v, %v", detail, err)
	}
}
