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
	scope := &runs.Scope{Pipelines: []string{"p/ci"}}
	for _, store := range []runs.Store{db, struct{ runs.Store }{db}} {
		service := runs.Service{Store: store}
		for q, want := range map[runs.PageQuery]string{
			{}: "e,d,c,b,a,old,aged", {Project: "p", Pipeline: "ci"}: "d,c",
			{Project: "other"}: "a", {Pipeline: "ci"}: "d,c,a", {ID: "c"}: "c",
			{ID: "aged"}: "aged", {ID: "absent"}: "", {Search: " déPloY "}: "d",
			{History: true, Since: 20}:                                   "e,d,c,b",
			{History: true, Since: 10, Revision: "nE", Status: "failed"}: "c",
			{History: true, Status: "passed"}:                            "old",
			{History: true, Status: "failed", Scope: scope}:              "d,c",
			{Search: "P/CI", Status: "failed"}:                           "d,c", {Status: "failed"}: "d,c,a",
			{Search: "b", Status: "waiting"}: "b",
			{Status: "active"}:               "e,b", {Phase: "waiting"}: "b",
			{Status: "interrupted"}: "aged", {Status: "running"}: "e",
			{Scope: &runs.Scope{}}: "",
			{Scope: scope}:         "d,c",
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

func TestPipelineRunPages(t *testing.T) {
	testPipelineRunPages(t, filepath.Join(t.TempDir(), "runs.db"))
}

func testPipelineRunPages(t *testing.T, path string) {
	ctx := t.Context()
	db := statsDB(t, path)
	if _, err := db.db.ExecContext(ctx, `
		INSERT INTO pipeline_runs VALUES
			('job-a','p','ci','RÉV-%_','private-input'), ('job-b','p','ci','main',''),
			('job-c','p','ci','RÉV-%_',''), ('job-d','p','ci','main',''),
			('job-e','p','ci','main',''), ('job-f','p','ci','main',''),
			('job-g','p','ci','main',''), ('job-h','p','ci','main',''),
			('other','p','cd','RÉV-%_','');
		INSERT INTO launch_failures SELECT run,5,6,'private-message' FROM pipeline_runs WHERE run<>'job-a';
		INSERT INTO run_access VALUES
			('job-a','private-actor','trigger:private-a','private-worker'),
			('job-b','','trigger:private-b',''), ('job-c','','trigger:private-c',''),
			('job-d','','trigger:private-expired',''), ('job-e','','catalog',''),
			('job-f','','submission',''), ('job-g','','private-unknown','');`); err != nil {
		t.Fatal(err)
	}
	child := childRequest("job-a", 1)
	record(t, db, "job-a", engine.Event{Kind: engine.Started, At: 5},
		engine.Event{Kind: engine.Ready, Children: []engine.ChildRequest{child}}, childWait())
	record(t, db, child.ID, childStart(child))
	if _, err := db.db.ExecContext(ctx, `
		INSERT INTO pipeline_runs SELECT child,'p','ci','RÉV-%_','' FROM child_runs;
		INSERT INTO run_access SELECT child,'','child:'||parent,'' FROM child_runs;`); err != nil {
		t.Fatal(err)
	}
	s := runs.Service{Store: db}
	scope := &runs.Scope{Pipelines: []string{"p/ci"}}
	q := runs.PageQuery{Project: "p", Pipeline: "ci", Scope: scope, Limit: 10}
	page, err := s.Page(ctx, q)
	if err != nil || len(page.Runs) != 8 || page.Runs[7].Source != "trigger" || page.Runs[3].Source != "manual" {
		t.Fatalf("journal without trigger tables: %+v, %v", page, err)
	}
	if _, err := db.db.ExecContext(ctx, `
		CREATE TABLE trigger_deliveries(id TEXT PRIMARY KEY,run TEXT,dedupe TEXT);
		INSERT INTO trigger_deliveries VALUES ('private-a','job-a','time:private-when'),
			('private-b','job-b','run:private-parent'), ('private-c','job-c','time:private-when'),
			('private-expired','other','run:private-mismatch');`); err != nil {
		t.Fatal(err)
	}
	page, err = s.Page(ctx, q)
	if err != nil || len(page.Runs) != 8 || page.Next != nil {
		t.Fatalf("pipeline roots: %+v, %v", page, err)
	}
	for i, want := range []string{"", "", "submission", "manual", "trigger", "schedule", "pipeline", "schedule"} {
		if row := page.Runs[i]; row.Source != want {
			t.Errorf("%s: source %q, want %q", row.ID, row.Source, want)
		}
	}
	// All launches tie, including the waiting journal and rejected launches.
	// Both source and revision matches span nonmatching rows.
	for _, tc := range []struct{ search, phase, ids string }{
		{"  SchEDuLe  ", "", "job-c,job-a"},
		{"rév-%_", "", "job-c,job-a"},
		{"SCHE", "waiting", "job-a"},
		{"rÉv", "failed", "job-c"},
		{"joB-B", "", "job-b"},
		{"p/CI", "waiting", "job-a"},
		{"private", "", ""},
		{"child", "", ""},
	} {
		query := q
		query.Search, query.Phase, query.Limit = tc.search, tc.phase, 1
		var ids []string
		for {
			got, err := s.Page(ctx, query)
			if err != nil || len(got.Runs) > 1 {
				t.Fatalf("%+v: %+v, %v", query, got, err)
			}
			for _, row := range got.Runs {
				ids = append(ids, row.ID)
			}
			if got.Next == nil {
				break
			}
			if !strings.Contains(tc.ids, ",") || len(ids) != 1 || got.Next.ID != ids[0] || got.Next.StartedAt != 5 {
				t.Fatalf("unexpected cursor for %+v: %+v", query, got)
			}
			query.Before = got.Next
		}
		if strings.Join(ids, ",") != tc.ids {
			t.Errorf("%+v: got %v, want %s", tc, ids, tc.ids)
		}
	}
	q.ID, q.Search = child.ID, "CHILD"
	page, err = s.Page(ctx, q)
	if err != nil || len(page.Runs) != 1 || page.Runs[0].Source != "child" {
		t.Fatalf("explicit child lookup: %+v, %v", page, err)
	}
	page, err = s.Page(ctx, runs.PageQuery{Scope: scope, Limit: 1})
	if err != nil || len(page.Runs) != 1 || page.Runs[0].ID != child.ID || page.Runs[0].Source != "" {
		t.Fatalf("general history: %+v, %v", page, err)
	}
	// With the same pipeline constraint, global history retains children,
	// hides origins and searches only the ID, name and catalog path.
	for _, tc := range []struct {
		source, revision, search, phase string
		since                           int64
		ids                             string
	}{
		{"", "réV-%_", "", "", 5, child.ID + ",job-c,job-a"},
		{"child", "RÉV", "p/CI", "", 10, child.ID},
		{"schedule", "rév-%", "", "", 5, "job-c,job-a"},
		{"schedule", "", "", "waiting", 5, "job-a"},
		{"pipeline", "Ma", "", "failed", 0, "job-b"},
		{"trigger", "", "", "", 0, "job-d"},
		{"manual", "", "", "", 0, "job-e"},
		{"submission", "", "", "", 0, "job-f"},
		{"", "", "schedule", "", 0, ""},
		{"", "", "rév", "", 0, ""},
		{"", "%_", "", "", 0, ""},
		{"schedule", "", "", "", 6, ""},
	} {
		filter := runs.PageQuery{History: true, Scope: scope, Project: "p", Pipeline: "ci", Limit: 1,
			Source: tc.source, Revision: tc.revision, Since: tc.since, Search: tc.search, Phase: tc.phase}
		var ids []string
		for {
			got, err := s.Page(ctx, filter)
			if err != nil || len(got.Runs) > 1 {
				t.Fatalf("%+v: %+v, %v", filter, got, err)
			}
			for _, row := range got.Runs {
				if row.Source != "" {
					t.Fatalf("source in global history: %+v", row)
				}
				ids = append(ids, row.ID)
			}
			if got.Next == nil {
				break
			}
			if len(got.Runs) == 0 || got.Next.ID != got.Runs[0].ID || len(ids) >= len(strings.Split(tc.ids, ",")) {
				t.Fatalf("unexpected cursor for %+v: %+v", tc, got)
			}
			filter.Before = got.Next
		}
		if strings.Join(ids, ",") != tc.ids {
			t.Errorf("%+v: got %v, want %s", tc, ids, tc.ids)
		}
	}
}

func TestRunPagePlan(t *testing.T) {
	db := statsDB(t, filepath.Join(t.TempDir(), "runs.db"))
	if _, err := db.db.ExecContext(t.Context(), `CREATE TABLE trigger_deliveries(id TEXT PRIMARY KEY,run TEXT,dedupe TEXT)`); err != nil {
		t.Fatal(err)
	}
	before := &runs.Cursor{StartedAt: 42, ID: "b"}
	for q, want := range map[runs.PageQuery][]string{
		{Limit: 10}: {"run_time", "launch_time"},
		{Limit: 50, History: true, Status: "passed"}:                              {"run_time", "SEARCH run_endings USING PRIMARY KEY"},
		{Limit: 50, History: true, Status: "failed", Before: before}:              {"run<?", "(accepted,run)<", "SEARCH run_endings USING PRIMARY KEY"},
		{Limit: 50, History: true, Search: "build"}:                               {"run_time", "launch_time"},
		{Limit: 10, History: true, Source: "schedule", Since: 12, Revision: "R%"}: {"run_time", "launch_time", "SEARCH a USING PRIMARY KEY", "SEARCH d USING INDEX"},
		{Limit: 50, Scope: &runs.Scope{Pipelines: []string{"p/ci"}}}:              {"run_time", "launch_time"},
		{Limit: 10, Before: before}:                                               {"run<?", "(accepted,run)<"},
		{Limit: 1, ID: "b"}:                                                       {"SEARCH events USING PRIMARY KEY", "SEARCH launch_failures USING PRIMARY KEY"},
		{Limit: 1, Project: "p", Pipeline: "ci"}:                                  {"pipeline_scope", "SEARCH a USING PRIMARY KEY", "SEARCH d USING INDEX"},
	} {
		query, args := db.pageSQL(q, true)
		if !q.ForPipeline() && q.Source == "" && (strings.Contains(query, "run_access") || strings.Contains(query, "trigger_deliveries") || strings.Contains(query, "child_runs")) {
			t.Errorf("pipeline lookups on a general page: %+v", q)
		}
		plan := historyPlan(t, db, query, args)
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

func historyPlan(t *testing.T, db *Store, query string, args []any) string {
	t.Helper()
	rows, err := db.db.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+query, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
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
	return plan
}
