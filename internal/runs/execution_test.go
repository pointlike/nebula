package runs_test

import (
	"fmt"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

func TestPhasePageCursorAcrossNonmatchingBatches(t *testing.T) {
	s := service(t)
	ctx := t.Context()
	start := time.Now().UnixMicro()
	// The first two visible rows are separated by a full page of live
	// work. Every row has the same timestamp and lifecycle status.
	for i := range 55 {
		if err := s.Store.Append(ctx, fmt.Sprintf("job-%02d", i), 0, engine.Event{Kind: engine.Started, At: start}); err != nil {
			t.Fatal(err)
		}
	}
	s.Live = func(ids []string) map[string]runs.Execution {
		result := make(map[string]runs.Execution, len(ids))
		for _, id := range ids {
			if id == "job-54" || id == "job-02" {
				result[id] = runs.Execution{Phase: "queued", Queued: 1}
			} else {
				result[id] = runs.Execution{Phase: "running", Executing: 1}
			}
		}
		return result
	}
	q := runs.PageQuery{Phase: "queued", Limit: 1}
	for i, want := range []string{"job-54", "job-02"} {
		page, err := s.Page(ctx, q)
		if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != want ||
			(page.Next == nil) != (i == 1) || page.RefreshAt.IsZero() {
			t.Fatalf("want %s, got %+v: %v", want, page, err)
		}
		q.Before = page.Next
	}
}
