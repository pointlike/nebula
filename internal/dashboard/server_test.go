package dashboard_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/runs"
)

func TestHistoryWindow(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db, err := history.Open(ctx, filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seedTrace(t, db, 8)
	// A later run pushes the pinned run outside the visible history.
	if err := db.Append(ctx, "later", 0, engine.Event{Kind: engine.Started, At: time.Now().UnixMicro() + 1}); err != nil {
		t.Fatal(err)
	}
	h := dashboard.Handler(runs.Service{Store: db}, "runs.db")
	get := func(path string, code int, out any) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/api/"+path, nil))
		if w.Code != code {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
		if out != nil {
			if err := json.Unmarshal(w.Body.Bytes(), out); err != nil {
				t.Fatal(err)
			}
		}
	}
	get("me", http.StatusNoContent, nil)
	for _, path := range []string{"runs?limit=0", "runs?before=1", "runs?phase=active", "events?phase=queued&status=running",
		"run?id=build&limit=1&offset=-1", "run?id=build&limit=99999"} {
		get(path, 400, nil)
	}
	var result struct {
		runs.Detail
		Totals struct{ Steps, Passed int }
	}
	get("run?id=build&offset=6&limit=3", 200, &result)
	if len(result.Nodes) != 2 || result.Nodes[0].ID != 7 || len(result.Values) != 2 ||
		string(result.Values[8].Output) != "7" || result.Totals.Steps != 8 || result.Totals.Passed != 8 {
		t.Fatalf("last graph page: %+v", result)
	}
	var page runs.Page
	get("runs?id=build", 200, &page)
	if len(page.Runs) != 1 || page.Runs[0].ID != "build" {
		t.Fatal(page)
	}
	srv := httptest.NewServer(h)
	defer srv.Close()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, srv.URL+"/api/events?limit=1&watch=build&delta=1", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	scan := bufio.NewScanner(resp.Body)
	next := func(out any) {
		t.Helper()
		for scan.Scan() {
			if data, ok := strings.CutPrefix(scan.Text(), "data: "); ok {
				if err := json.Unmarshal([]byte(data), out); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		t.Fatalf("stream stopped: %v", scan.Err())
	}
	var first struct {
		runs.Page
		Selected runs.Summary
	}
	next(&first)
	if len(first.Runs) != 1 || first.Runs[0].ID != "later" || first.Next == nil || first.Selected.ID != "build" {
		t.Fatal(first)
	}
	if err := db.AppendLogs(ctx, "later", []runs.Log{{ID: 1, Text: "ready"}}); err != nil {
		t.Fatal(err)
	}
	var diff struct{ Runs, Updates []runs.Summary }
	next(&diff)
	if diff.Runs != nil || len(diff.Updates) != 1 || diff.Updates[0].LogCursor == 0 {
		t.Fatal(diff)
	}
	if err := db.AppendLogs(ctx, "build", []runs.Log{{ID: 8, Text: "last line"}}); err != nil {
		t.Fatal(err)
	}
	var pinned struct {
		Runs     []runs.Summary
		Selected runs.Summary
	}
	next(&pinned)
	if pinned.Runs != nil || pinned.Selected.ID != "build" || pinned.Selected.LogCursor == 0 {
		t.Fatal(pinned)
	}
	resp.Body.Close()
	resp, err = srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	scan = bufio.NewScanner(resp.Body)
	first.Runs, first.Selected = nil, runs.Summary{}
	next(&first)
	if len(first.Runs) != 1 || first.Runs[0] != diff.Updates[0] || first.Selected != pinned.Selected {
		t.Fatalf("reconnect lost updates: %+v", first)
	}
}

func TestOffPageAttemptBlocksResume(t *testing.T) {
	db, err := history.Open(t.Context(), filepath.Join(t.TempDir(), "runs.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	dispatch := engine.Event{Kind: engine.Dispatched}
	for i, policy := range []string{"repeat", ""} {
		id := engine.ID(i + 1)
		dispatch.Invocations = append(dispatch.Invocations, engine.Invocation{ID: id, Name: "work", Kind: "step"})
		dispatch.Attempts = append(dispatch.Attempts, engine.Attempt{Invocation: id, Number: 1, Recovery: policy})
	}
	for i, event := range []engine.Event{{Kind: engine.Started, At: 1}, dispatch} {
		if err := db.Append(t.Context(), "job", i, event); err != nil {
			t.Fatal(err)
		}
	}
	w := httptest.NewRecorder()
	dashboard.Handler(runs.Service{Store: db}, "runs.db").ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/api/run?id=job&limit=1", nil))
	var d struct {
		runs.Detail
		Totals struct {
			Unknown   int
			CanResume bool
			Issue     engine.ID
		}
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &d) != nil || d.Status != "interrupted" || len(d.Nodes) != 1 ||
		!d.Nodes[0].CanRepeat() || d.Totals.Unknown != 2 || d.Totals.CanResume || d.Totals.Issue != 2 {
		t.Fatalf("resume decision must include the second attempt: %d %s", w.Code, w.Body)
	}
}

// Use separate SQLite connections, as when `run` and `ui` live in different
// processes. Observe a log before completion, then cancel with work queued.
func TestLiveRunAndCancellation(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 8*time.Second)
	defer stop()
	path := filepath.Join(t.TempDir(), "history.db")
	open := func() runs.Service {
		db, err := history.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		return runs.Service{Store: db}
	}
	reader, writer := open(), open()
	server := httptest.NewServer(dashboard.Handler(reader, path))
	defer server.Close()
	call := func(method, url string, header bool, status int) io.ReadCloser {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+url, nil)
		if err != nil {
			t.Fatal(err)
		}
		if header {
			req.Header.Set("X-Nebula-Action", "cancel")
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != status {
			res.Body.Close()
			t.Fatalf("%s %s: %s", method, url, res.Status)
		}
		return res.Body
	}
	get := func(url string, v any) {
		t.Helper()
		body := call("GET", url, false, 200)
		defer body.Close()
		if err := json.NewDecoder(body).Decode(v); err != nil {
			t.Fatal(err)
		}
	}
	events := call("GET", "/api/events", false, 200)
	defer events.Close()
	scan := bufio.NewScanner(events)
	next := func() []runs.Summary {
		t.Helper()
		for scan.Scan() {
			if data, ok := strings.CutPrefix(scan.Text(), "data: "); ok {
				var snapshot struct{ Runs []runs.Summary }
				if err := json.Unmarshal([]byte(data), &snapshot); err != nil {
					t.Fatal(err)
				}
				return snapshot.Runs
			}
		}
		t.Fatalf("event stream stopped: %v", scan.Err())
		return nil
	}
	if list := next(); len(list) != 0 {
		t.Fatalf("initial runs: %+v", list)
	}
	run := engine.Run{
		ID: "test/a", Definition: "release", Parallelism: 1,
		Steps: engine.Registry{"work": engine.Step(func(ctx context.Context, i int) (int, error) {
			if i != 1 {
				t.Error("queued handler started after cancellation")
			}
			io.WriteString(engine.LogWriter(ctx, "stdout", nil), "before cancel\n")
			<-ctx.Done()
			return 0, ctx.Err()
		})},
	}
	advance := func([]engine.Result) (engine.Turn, error) {
		return engine.Turn{
			Changes: engine.Changes{Invocations: []engine.Invocation{
				{ID: 1, Kind: "pipeline", Name: "release"},
				{ID: 2, Kind: "step", Name: "work", Parent: 1},
				{ID: 3, Kind: "step", Name: "work", Parent: 1},
			}},
			Commands: []engine.Command{{ID: 2, Input: json.RawMessage("1")}, {ID: 3, Input: json.RawMessage("2")}},
		}, nil
	}
	execution, flush := writer.Record(ctx, &run)
	done := make(chan error, 1)
	go func() {
		_, err := run.Execute(execution, advance)
		done <- errors.Join(err, flush())
	}()
	for {
		list := next()
		if len(list) == 1 && list[0].Heartbeat != 0 && list[0].LogCursor > 0 {
			if list[0].Name != "release" || list[0].Status != "running" {
				t.Fatalf("live summary: %+v", list)
			}
			break
		}
	}
	const query = "?id=test%2Fa"
	var live runs.Detail
	get("/api/run"+query, &live)
	if live.Phase != "running" || live.Executing != 1 || live.Queued != 1 ||
		len(live.Nodes) != 3 || live.Nodes[1].Status != "running" || live.Nodes[2].Status != "dispatched" || string(live.Values[2].Input) != "1" {
		t.Fatalf("live detail: %+v", live)
	}
	var window struct {
		runs.Detail
		Totals struct{ Active engine.ID }
	}
	get("/api/run"+query+"&offset=2&limit=1", &window)
	if len(window.Nodes) != 1 || window.Nodes[0].ID != 3 || window.Totals.Active != 2 || len(window.Values) != 1 {
		t.Fatalf("follow should locate the executing step outside the queued step's page: %+v", window)
	}
	var page runs.LogPage
	get("/api/logs"+query, &page)
	if len(page.Logs) != 1 || page.Logs[0].Text != "before cancel\n" || page.Logs[0].ID != 2 {
		t.Fatalf("logs: %+v", page)
	}
	call("POST", "/api/cancel"+query, false, 403).Close()
	call("POST", "/api/cancel"+query, true, 200).Close()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("execute: %v", err)
	}
	var final struct {
		runs.Detail
		runs.WallTime
	}
	get("/api/run"+query, &final)
	if final.Status != "canceled" || final.Phase != "" || final.TimingAt != 0 ||
		final.ExecutionUs != final.Nodes[1].DurationUs || final.QueueUs+final.ExecutionUs > final.DurationUs || final.Nodes[1].DurationUs <= 0 ||
		final.Nodes[2].Status != "canceled" || final.Nodes[2].Timing != nil {
		t.Fatalf("canceled trace: %+v", final)
	}
	call("POST", "/api/cancel"+query, true, 409).Close()
	run.Resume = true
	if _, err := run.Execute(ctx, advance); !errors.Is(err, engine.ErrCanceled) {
		t.Fatalf("resume: %v", err)
	}
}
