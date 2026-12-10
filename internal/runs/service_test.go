package runs_test

import (
	"context"
	"encoding/json"
	"io"
	"path/filepath"
	"strings"
	"testing"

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
