package history

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"nebula/internal/engine"
	"nebula/internal/runs"
)

func TestHistoryScanDoesNotHoldWriter(t *testing.T) {
	db := statsDB(t, filepath.Join(t.TempDir(), "runs.db"))
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	start := engine.Event{Kind: engine.Started, At: time.Now().UnixMicro()}
	record(t, db, "live", start)
	page, err := db.Page(ctx, runs.PageQuery{Limit: 1, Status: "interrupted"})
	if err != nil || len(page.Runs) != 0 || page.RefreshAt.IsZero() {
		t.Fatalf("heartbeat will expire outside filtered results: %+v, %v", page, err)
	}
	// Commit on this adapter during a scan. The open WAL snapshot must
	// neither include the new row nor prevent its commit.
	var seen []string
	err = db.scanRuns(ctx, runs.PageQuery{}, func(r runs.Summary) bool {
		seen = append(seen, r.ID)
		if err := db.Append(ctx, "later", 0, start); err != nil {
			t.Fatal(err)
		}
		return true
	})
	if err != nil || !slices.Equal(seen, []string{"live"}) {
		t.Fatalf("scan: %v, %v", seen, err)
	}
}

func TestRunPages(t *testing.T) {
	testRunPages(t, filepath.Join(t.TempDir(), "runs.db"))
}

func testRunPages(t *testing.T, path string) {
	ctx := t.Context()
	writer := statsDB(t, path)
	if _, err := writer.db.ExecContext(ctx, `
		INSERT INTO pipeline_runs VALUES
			('d','p','ci','old',''), ('c','p','ci','new',''), ('a','other','ci','v1','');
		INSERT INTO launch_failures VALUES ('c',20,42,'private'), ('a',10,11,'private'),
			('orphan',100,110,'private')`); err != nil {
		t.Fatal(err)
	}
	start := engine.Event{Kind: engine.Started, At: 20}
	record(t, writer, "e", start)
	record(t, writer, "d", start, engine.Event{Kind: engine.Dispatched, Changes: engine.Changes{
		Invocations: []engine.Invocation{{ID: 1, Name: "DÉPLOY"}},
	}}, engine.Event{Kind: engine.Finished, At: 30, Failure: "oops"})
	record(t, writer, "b", start, engine.Event{Kind: engine.Waiting, At: 25, WakeAt: 50, WaitReason: "retry"})
	record(t, writer, "old", engine.Event{Kind: engine.Started, At: 5}, engine.Event{Kind: engine.Finished, At: 6})
	record(t, writer, "aged", engine.Event{Kind: engine.Started, At: 5})
	db := statsDB(t, path)
	s := runs.Service{Store: db}
	rev, err := db.Revision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Heartbeat(ctx, "e", nil); err != nil {
		t.Fatal(err)
	}
	if err := writer.AppendLogs(ctx, "e", []runs.Log{{Text: "hello"}}); err != nil {
		t.Fatal(err)
	}
	if logs, err := db.Logs(ctx, "e", 0); err != nil || logs.Cursor != 1 || len(logs.Logs) != 1 || logs.Logs[0].Text != "hello" {
		t.Fatalf("log page: %+v %v", logs, err)
	}
	if ok, err := writer.RequestCancel(ctx, "e", 0); err != nil || !ok {
		t.Fatalf("cancel running: %t %v", ok, err)
	}
	if now, err := db.Revision(ctx); err != nil || now == rev {
		t.Fatalf("missing external change: %d %v", now, err)
	}
	list, err := s.List(ctx)
	if err != nil || len(list) != 7 || !list[0].Canceling || list[0].Heartbeat == 0 || list[0].LogCursor != 1 ||
		list[1].Name != "DÉPLOY" || list[1].Revision != "old" || list[1].EndedAt != 30 ||
		list[2].Version != 0 || list[2].Name != "ci" || list[2].Revision != "new" || list[2].EndedAt != 42 ||
		list[3].WakeAt != 50 || list[3].Status != "waiting" || list[3].Reason != "retry" || list[5].Status != "passed" {
		t.Fatalf("unexpected summaries: %+v %v", list, err)
	}
	// Compare the indexed path and a Store exposing only List.
	for _, store := range []runs.Store{db, struct{ runs.Store }{db}} {
		service := runs.Service{Store: store}
		for q, want := range map[runs.PageQuery]string{
			{}: "e,d,c,b,a,old,aged", {Project: "p", Pipeline: "ci"}: "d,c",
			{Project: "other"}: "a", {Pipeline: "ci"}: "d,c,a", {ID: "c"}: "c",
			{ID: "aged"}: "aged", {ID: "absent"}: "", {Search: " déPloY "}: "d",
			{Search: "P/CI", Status: "failed"}: "d,c", {Status: "failed"}: "d,c,a",
			{Search: "b", Status: "waiting"}: "b",
			{Status: "active"}:               "e,b", {Phase: "waiting"}: "b",
			{Status: "interrupted"}: "aged", {Status: "running"}: "e",
			{Scope: &runs.Scope{}}:                            "",
			{Scope: &runs.Scope{Pipelines: []string{"p/ci"}}}: "d,c",
			{Scope: &runs.Scope{Projects: []string{"other"}}}: "a",
		} {
			q.Limit = 2
			var ids []string
			for {
				page, err := service.Page(ctx, q)
				if err != nil || page.Runs == nil || len(page.Runs) > q.Limit {
					t.Fatalf("%+v: %+v %v", q, page, err)
				}
				for _, run := range page.Runs {
					ids = append(ids, run.ID)
					if !slices.Contains(list, run) {
						t.Fatalf("summary differs from List: %+v", run)
					}
				}
				if page.Next == nil {
					break
				}
				if len(page.Runs) != q.Limit || len(ids) >= len(strings.Split(want, ",")) {
					t.Fatalf("%+v: spurious cursor after %v", q, ids)
				}
				q.Before = page.Next
			}
			if strings.Join(ids, ",") != want {
				t.Fatalf("%+v: got %v, want %s", q, ids, want)
			}
		}
	}
	if ok, err := s.Cancel(ctx, "b"); !ok || err != nil {
		t.Fatalf("direct cancellation: %t %v", ok, err)
	}
	page, err := s.Page(ctx, runs.PageQuery{Limit: 1, ID: "b"})
	if err != nil || len(page.Runs) != 1 || page.Runs[0].Status != "canceled" || page.Runs[0].Version != 3 ||
		page.Runs[0].WakeAt != 0 || page.Runs[0].Reason != "" {
		t.Fatalf("canceled: %+v %v", page, err)
	}

	// Legacy and unrecognized reasons must stay unknown. Keep the deadline,
	// including the full-width child sentinel, without consulting the graph.
	for id, reason := range map[string]string{"legacy": "", "unknown": "release.ok/private-key"} {
		record(t, writer, id, start, engine.Event{Kind: engine.Waiting, At: 25, WakeAt: engine.ChildWake, WaitReason: reason})
	}
	page, err = db.Page(ctx, runs.PageQuery{Limit: 2, Status: "waiting"})
	if err != nil || len(page.Runs) != 2 {
		t.Fatalf("waiting page: %+v %v", page, err)
	}
	for _, row := range page.Runs {
		if row.WakeAt != engine.ChildWake || row.Reason != "" {
			t.Errorf("unexpected wait metadata: %+v", row)
		}
	}
}

func TestRunPagePlan(t *testing.T) {
	db := statsDB(t, filepath.Join(t.TempDir(), "runs.db"))
	for q, want := range map[runs.PageQuery][]string{
		{Limit: 10}: {"run_time", "launch_time"},
		{Limit: 50, Scope: &runs.Scope{Pipelines: []string{"p/ci"}}}: {"run_time", "launch_time"},
		{Limit: 10, Before: &runs.Cursor{StartedAt: 42, ID: "b"}}:    {"run<?", "(accepted,run)<"},
		{Limit: 1, ID: "b"}:                      {"SEARCH events USING PRIMARY KEY", "SEARCH launch_failures USING PRIMARY KEY"},
		{Limit: 1, Project: "p", Pipeline: "ci"}: {"pipeline_scope"},
	} {
		query, args := db.pageSQL(q)
		rows, err := db.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		var plan string
		for rows.Next() {
			var n int
			var detail string
			if err := rows.Scan(&n, &n, &n, &detail); err != nil {
				t.Fatal(err)
			}
			plan += detail + "\n"
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if q.Project == "" && strings.Contains(plan, "TEMP B-TREE") {
			t.Errorf("unexpected sort for %+v:\n%s", q, plan)
		}
		for _, seek := range want {
			if !strings.Contains(plan, seek) {
				t.Errorf("expected %q for %+v:\n%s", seek, q, plan)
			}
		}
	}
}
