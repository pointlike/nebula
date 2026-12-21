package dashboard_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/environment"
	"nebula/internal/history"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

func scopedDB(t *testing.T) *history.Store {
	t.Helper()
	path := filepath.Join(t.TempDir(), "history.db")
	db, err := history.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	catalog, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer catalog.Close()
	if _, err := catalog.ExecContext(t.Context(), `
		INSERT INTO pipeline_runs(run,project,pipeline,revision,parameters) VALUES
			('hidden','b','private','r',X''), ('denied','c','ci','r',X''),
			('top','a','test','r',X''), ('job','b','ci','r',X''),
			('init','a','ci','r',X''), ('old','b','ci','r',X'');
		CREATE TABLE trigger_deliveries(id TEXT PRIMARY KEY, run TEXT, dedupe TEXT);
		INSERT INTO run_access VALUES ('job','private-actor','trigger:private-delivery','private-worker'),
			('old','','catalog',''),('hidden','','catalog','');
		INSERT INTO launch_failures VALUES ('denied',70,71,'private'), ('init',50,51,'private')`); err != nil {
		t.Fatal(err)
	}
	for id, at := range map[string]int64{"local": 90, "hidden": 80, "top": 60, "job": 50, "old": 40} {
		end := engine.Event{Kind: engine.Finished, At: at + 1, Failure: "private", Changes: engine.Changes{
			Invocations: []engine.Invocation{{ID: 1, Kind: "pipeline", Name: "DÉPLOY"}},
		}}
		if id == "top" {
			end.Failure = ""
		}
		appendEvents(t, db, id, engine.Event{Kind: engine.Started, At: at}, end)
	}
	return db
}

func appendEvents(t *testing.T, db *history.Store, id string, events ...engine.Event) {
	t.Helper()
	for i, event := range events {
		if err := db.Append(t.Context(), id, i, event); err != nil {
			t.Fatal(err)
		}
	}
}

func request(t *testing.T, h http.Handler, a *dashboard.Access, path string, status int) string {
	t.Helper()
	method := http.MethodGet
	if strings.HasPrefix(path, "cancel?") {
		method = http.MethodPost
	}
	req := httptest.NewRequestWithContext(dashboard.WithAccess(t.Context(), a), method, "http://localhost/api/"+path, nil)
	req.Header.Set("X-Nebula-Action", "cancel")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != status {
		t.Fatalf("%s: %d %s", path, w.Code, w.Body)
	}
	return w.Body.String()
}

func TestScopedRunPages(t *testing.T) {
	db := scopedDB(t)
	a := &dashboard.Access{Projects: []string{"a"}, Pipelines: []string{"b/ci"},
		Check: func(context.Context, string) (dashboard.RunAccess, error) {
			t.Fatal("run lists must not check individual resources")
			return dashboard.RunAccess{}, nil
		}}
	for _, store := range []runs.Store{db, struct{ runs.Store }{db}} {
		h := dashboard.CoordinatorHandler(runs.Service{Store: store}, "private.db", func() uint64 { return 1 }, true, nil)
		for _, test := range []struct {
			access *dashboard.Access
			query  string
			ids    string
			next   bool
		}{
			{a, "limit=2", "top,job", true},
			{a, "limit=2&before=50&beforeID=job", "init,old", false},
			{a, "project=b&pipeline=private", "", false},
			{a, "project=c", "", false},
			{a, "pipeline=ci&status=failed&limit=1&q=CI", "job", true},
			{a, "status=failed&q=+dÉploy+&limit=2", "job,old", false},
			{a, "id=hidden", "", false},
			{a, "id=job&before=50&beforeID=job", "", false},
			{&dashboard.Access{}, "", "", false},
			{&dashboard.Access{Pipelines: []string{"b/ci"}}, "", "job,old", false},
			{&dashboard.Access{Projects: []string{"a"}}, "", "top,init", false},
			{&dashboard.Access{Projects: []string{"*"}}, "", "hidden,denied,top,job,init,old", false},
			{&dashboard.Access{All: true}, "limit=1", "local", true},
			{nil, "limit=1", "local", true},
		} {
			body := request(t, h, test.access, "runs?"+test.query, 200)
			var page runs.Page
			if err := json.Unmarshal([]byte(body), &page); err != nil {
				t.Fatal(err)
			}
			var ids []string
			for _, run := range page.Runs {
				ids = append(ids, run.ID)
			}
			if page.Runs == nil || strings.Join(ids, ",") != test.ids || (page.Next != nil) != test.next {
				t.Errorf("%T %s: expected %q next=%v, got %s", store, test.query, test.ids, test.next, body)
			}
		}
	}
}

type streamWriter struct {
	*httptest.ResponseRecorder
	onFlush func()
}

func (w streamWriter) Flush() { w.onFlush() }

func TestHistoryOptIn(t *testing.T) {
	db := scopedDB(t)
	service := runs.Service{Store: db}
	h := dashboard.CoordinatorHandler(service, "private.db", func() uint64 { return 1 }, true, nil)
	a := &dashboard.Access{Pipelines: []string{"b/ci"}}
	// Unknown list options have no effect on a pre-existing catalog query.
	legacy := request(t, h, a, "runs?project=b&pipeline=ci&q=trigger&source=manual&since=bad&revision=other", 200)
	if !strings.Contains(legacy, `"source":"trigger"`) {
		t.Fatal(legacy)
	}
	for _, path := range []string{"events", "runs"} {
		for _, invalid := range []string{"source=trigger:private-delivery", "source=other", "since=-1", "since=1.2", "since=", "since=9223372036854775808"} {
			request(t, h, a, path+"?history=1&"+invalid, 400)
		}
	}
	const query = "?history=1&project=b&pipeline=ci&source=trigger&revision=R&since=50&phase=failed"
	if got := request(t, h, a, "runs"+query+"&q=trigger", 200); strings.TrimSpace(got) != `{"runs":[]}` {
		t.Fatal(got)
	}
	ctx, cancel := context.WithTimeout(dashboard.WithAccess(t.Context(), a), 2*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/api/events"+query, nil)
	w := streamWriter{httptest.NewRecorder(), cancel}
	h.ServeHTTP(w, req)
	for _, body := range []string{request(t, h, a, "runs"+query, 200), strings.TrimPrefix(w.Body.String(), "data: ")} {
		var page runs.Page
		if json.Unmarshal([]byte(body), &page) != nil || len(page.Runs) != 1 || page.Runs[0].ID != "job" ||
			strings.Contains(body, "private") || strings.Contains(body, `"source"`) || strings.Contains(body, `"labels"`) {
			t.Errorf("history page: %s", body)
		}
	}
	request(t, dashboard.Handler(service, "local.db"), nil, "runs/meta?history=1", 404)
}

func TestHistoryMetadata(t *testing.T) {
	db := scopedDB(t)
	mux := http.NewServeMux()
	dashboard.OverviewRoutes(mux, runs.Service{Store: db}, db, nil)
	a := &dashboard.Access{Pipelines: []string{"b/ci"}}
	request(t, mux, a, "runs/meta", 400)
	request(t, mux, a, "runs/meta?history=1&limit=201", 400)
	for _, tc := range []struct {
		query, id, label string
		total            int
	}{
		{"limit=1", "job", "trigger", 2},
		{"limit=1&before=50&beforeID=job&phase=failed", "old", "manual", 2},
		{"project=b&pipeline=ci&revision=R&source=trigger&since=50&q=dÉploy", "job", "trigger", 1},
		{"status=active", "", "", 2},
		{"pipeline=private", "", "", 0},
		{"id=hidden", "", "", 0},
		{"source=manual", "old", "manual", 1},
	} {
		body := request(t, mux, a, "runs/meta?history=1&"+tc.query, 200)
		var meta struct {
			Labels map[string]history.RunLabel
			Counts *history.RunCounts
		}
		if json.Unmarshal([]byte(body), &meta) != nil || strings.Contains(body, "private") || strings.Contains(body, "hidden") ||
			meta.Counts == nil || *meta.Counts != (history.RunCounts{All: tc.total, Failed: tc.total}) ||
			(tc.id == "" && len(meta.Labels) != 0) || (tc.id != "" && (len(meta.Labels) != 1 || meta.Labels[tc.id].Source != tc.label)) {
			t.Errorf("%s: %s", tc.query, body)
		}
	}
	checks := 0
	a.Valid = func() bool {
		checks++
		return checks == 1
	}
	if body := request(t, mux, a, "runs/meta?history=1", 403); strings.Contains(body, "job") {
		t.Fatal("sent labels after revocation")
	}
}

func TestPipelineRunSource(t *testing.T) {
	db := scopedDB(t)
	h := dashboard.CoordinatorHandler(runs.Service{Store: db}, "private.db", func() uint64 { return 1 }, true, nil)
	a := &dashboard.Access{Pipelines: []string{"b/ci"}}
	const query = "?project=b&pipeline=ci&phase=failed&q=TRIGger"
	body := request(t, h, a, "runs"+query, 200)
	if !strings.Contains(body, `"source":"trigger"`) || strings.Contains(body, "private") || strings.Contains(body, `"old"`) {
		t.Fatalf("pipeline page: %s", body)
	}
	for _, path := range []string{"runs?project=b&pipeline=ci&q=private", "runs?project=b&q=trigger", "runs?pipeline=ci&q=trigger"} {
		if got := request(t, h, a, path, 200); strings.TrimSpace(got) != `{"runs":[]}` {
			t.Errorf("%s: %s", path, got)
		}
	}
	ctx, cancel := context.WithTimeout(dashboard.WithAccess(t.Context(), a), 3*time.Second)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/api/events"+query+"&delta", nil)
	var messages int
	w := streamWriter{httptest.NewRecorder(), func() {
		messages++
		if messages == 1 {
			if err := db.AppendLogs(ctx, "job", []runs.Log{{Text: "private-log"}}); err != nil {
				t.Fatal(err)
			}
		} else {
			cancel()
		}
	}}
	h.ServeHTTP(w, req)
	stream := w.Body.String()
	if messages != 2 || strings.Count(stream, `"source":"trigger"`) != 2 ||
		!strings.Contains(stream, `"updates":[`) || strings.Contains(stream, "private") {
		t.Fatalf("pipeline snapshot and delta: %s", stream)
	}
}

func TestScopedRunStream(t *testing.T) {
	db := scopedDB(t)
	for _, watch := range []string{"hidden", "init", "revoked"} {
		valid := true
		a := &dashboard.Access{Projects: []string{"a"}, Valid: func() bool { return valid }}
		// Revocation while building a snapshot must prevent even the first write.
		version := func() uint64 {
			if watch == "revoked" {
				valid = false
			}
			return 1
		}
		h := dashboard.CoordinatorHandler(runs.Service{Store: db}, "private.db", version, true, nil)
		ctx, cancel := context.WithTimeout(dashboard.WithAccess(t.Context(), a), 2*time.Second)
		req := httptest.NewRequestWithContext(ctx, "GET", "http://localhost/api/events?limit=1&delta&watch="+watch, nil)
		w := streamWriter{httptest.NewRecorder(), func() { valid = false }}
		h.ServeHTTP(w, req)
		err := ctx.Err()
		cancel()
		if err != nil {
			t.Fatal("idle stream did not stop on revocation")
		}
		body := w.Body.String()
		if watch == "revoked" {
			if body != "" {
				t.Fatalf("snapshot sent after revocation: %s", body)
			}
			continue
		}
		var s struct {
			runs.Page
			Database string
			Runner   bool
			Selected *runs.Summary
		}
		if json.Unmarshal([]byte(strings.TrimPrefix(body, "data: ")), &s) != nil ||
			s.Database != "" || !s.Runner || len(s.Runs) != 1 || s.Runs[0].ID != "top" ||
			(watch == "hidden" && s.Selected != nil) || (watch == "init" && (s.Selected == nil || s.Selected.ID != "init")) {
			t.Fatalf("watch=%s: %s", watch, body)
		}
	}
}

type guardedStore struct {
	*history.Store
	t             *testing.T
	allowPreviews bool
}

func (s *guardedStore) InspectEvents(ctx context.Context, id string, previews bool) ([]engine.Event, error) {
	if previews && !s.allowPreviews {
		s.t.Fatal("loaded unauthorized previews")
	}
	return s.Store.InspectEvents(ctx, id, previews)
}

func (s *guardedStore) InspectWindowEvents(ctx context.Context, id string, offset, limit int) ([]engine.Event, error) {
	if !s.allowPreviews {
		s.t.Fatal("loaded unauthorized window previews")
	}
	return s.Store.InspectWindowEvents(ctx, id, offset, limit)
}

func TestRunResourceAccess(t *testing.T) {
	db := scopedDB(t)
	store := &guardedStore{Store: db, t: t}
	h := dashboard.CoordinatorHandler(runs.Service{Store: store}, "private.db", func() uint64 { return 1 }, true, nil)
	digest := "sha256:" + strings.Repeat("a", 64)
	ref := json.RawMessage(`{"kind":"tree","size":42,"digest":"` + digest + `","note":"private-field"}`)
	env := &environment.Spec{Name: "private-env", Image: "private-image", Network: "none",
		Pin: &environment.Pin{Version: 1, Executor: "host", OS: "linux", Arch: "amd64"}}
	appendEvents(t, db, "build",
		engine.Event{Kind: engine.Started, At: 1},
		engine.Event{Kind: engine.Ready, Changes: engine.Changes{Invocations: []engine.Invocation{
			{ID: 1, Kind: "step", Name: "build", Handler: "exec"}, {ID: 2, Kind: "step", Name: "other"},
		}}, Attempts: []engine.Attempt{
			{Invocation: 1, Number: 1, Recovery: "repeat", Options: &scheduler.Options{Environment: env}},
			{Invocation: 2, Number: 1},
		}},
		engine.Event{Kind: engine.Authorized, Authorizations: []engine.Authorization{
			{Invocation: 1, Number: 1, Agent: "private-agent"}, {Invocation: 2, Number: 1, Agent: "local"},
		}},
		engine.Event{Kind: engine.Completed, Results: []engine.Result{
			{Invocation: 1, Attempt: 1, Output: ref, Cache: &engine.CacheInfo{Status: "hit", Key: "private-key"}},
			{Invocation: 2, Attempt: 1, Output: json.RawMessage(`"private-output"`)},
		}},
		engine.Event{Kind: engine.Finished, At: 2, Failure: "private-failure"},
	)
	appendEvents(t, db, "live", engine.Event{Kind: engine.Started, At: 1})
	if _, err := db.Heartbeat(t.Context(), "live", nil); err != nil {
		t.Fatal(err)
	}
	if err := db.AppendLogs(t.Context(), "build", []runs.Log{{ID: 1, Text: "private-log"}}); err != nil {
		t.Fatal(err)
	}
	grant := dashboard.RunAccess{Actor: "alice", Origin: "manual", RunAs: "bob", CanResume: true}
	a := &dashboard.Access{Check: func(_ context.Context, id string) (dashboard.RunAccess, error) {
		if id != "build" && id != "live" {
			return dashboard.RunAccess{}, runs.ErrNotFound
		}
		return grant, nil
	}}
	for _, path := range []string{"run?id=hidden", "run?id=hidden&view=names", "run?id=hidden&limit=1", "run?id=hidden&view=artifacts", "logs?id=hidden", "cancel?id=hidden"} {
		request(t, h, a, path, 404)
	}
	for _, path := range []string{"run?id=build", "run?id=build&limit=1"} {
		body := request(t, h, a, path, 200)
		var d struct {
			runs.Detail
			dashboard.RunAccess
		}
		if json.Unmarshal([]byte(body), &d) != nil || d.RunAccess != grant || d.Status != "failed" ||
			len(d.Nodes) == 0 || d.Values != nil || strings.Contains(body, "private") || !strings.Contains(body, `"canCancel":false`) {
			t.Fatalf("%s: %s", path, body)
		}
	}
	if names := request(t, h, a, "run?id=build&view=names", 200); strings.TrimSpace(names) != `["build","other"]` {
		t.Fatal(names)
	}
	request(t, h, a, "run?id=build&view=artifacts", 403)
	request(t, h, a, "logs?id=build", 403)
	request(t, h, a, "logs?id=build&invocation=1&attempt=1", 403)
	request(t, h, a, "cancel?id=live&actor=alice", 403)
	if canceled, err := db.CancelRequested(t.Context(), "live"); err != nil || canceled {
		t.Fatalf("unauthorized cancellation: %t %v", canceled, err)
	}
	grant.CanReadArtifacts = true
	request(t, h, a, "run?id=build&view=artifacts", 403)
	grant.CanReadLogs, grant.CanCancel = true, true
	request(t, h, a, "logs?id=build&invocation=1", 400)
	request(t, h, a, "logs?id=build&invocation=0&attempt=1", 400)
	request(t, h, a, "logs?id=build&invocation=1&attempt=1&after=0", 400)
	if body := request(t, h, a, "logs?id=build&invocation=1&attempt=1", 200); !strings.Contains(body, "private-log") {
		t.Fatal(body)
	}
	if body := request(t, h, a, "logs?id=build", 200); !strings.Contains(body, "private-log") {
		t.Fatal(body)
	}
	request(t, h, a, "cancel?id=live", 200)
	if canceled, err := db.CancelRequested(t.Context(), "live"); err != nil || !canceled {
		t.Fatalf("operator cancellation: %t %v", canceled, err)
	}
	grant.CanReadPreviews, store.allowPreviews = true, true
	body := request(t, h, a, "run?id=build&offset=1&limit=1", 200)
	if !strings.Contains(body, "private-output") || !strings.Contains(body, "private-failure") || strings.Contains(body, digest) {
		t.Fatalf("preview window: %s", body)
	}
	body = request(t, h, nil, "run?id=build", 200)
	if !strings.Contains(body, "private-agent") || !strings.Contains(body, "private-env") || strings.Contains(body, "canCancel") {
		t.Fatalf("standalone detail: %s", body)
	}
}
