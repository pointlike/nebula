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
	if len(live.Nodes) != 3 || live.Nodes[1].Status != "running" || live.Nodes[2].Status != "dispatched" || string(live.Values[2].Input) != "1" {
		t.Fatalf("live detail: %+v", live)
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
	var final runs.Detail
	get("/api/run"+query, &final)
	if final.Status != "canceled" || final.DurationUs <= 0 || final.Nodes[1].DurationUs <= 0 ||
		final.Nodes[2].Status != "canceled" || final.Nodes[2].Timing != nil {
		t.Fatalf("canceled trace: %+v", final)
	}
	call("POST", "/api/cancel"+query, true, 409).Close()
	run.Resume = true
	if _, err := run.Execute(ctx, advance); !errors.Is(err, engine.ErrCanceled) {
		t.Fatalf("resume: %v", err)
	}
}
