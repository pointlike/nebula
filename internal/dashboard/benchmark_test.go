package dashboard_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/runs"
)

// Use a real completed fan-out so the inspector reads the same journal and
// optional previews as it would after a standalone run.
func BenchmarkDashboard(b *testing.B) {
	n := 1_000
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		n = 100_000
	}
	open := func(b *testing.B) (*history.SQLite, http.Handler) {
		path := filepath.Join(b.TempDir(), "runs.db")
		db, err := history.Open(b.Context(), path)
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { db.Close() })
		return db, dashboard.Handler(runs.Service{Store: db}, path)
	}
	b.Run(fmt.Sprintf("steps=%d", n), func(b *testing.B) {
		for _, test := range []struct {
			name, query string
			count       int
		}{{"detail", "", n}, {"detailWindow", "&limit=200", 200}} {
			b.Run(test.name, func(b *testing.B) {
				db, handler := open(b)
				seedTrace(b, db, n)
				body := dashboardResponse(b, handler, "/api/run?id=build"+test.query)
				var detail runs.Detail
				if err := json.Unmarshal(body, &detail); err != nil || detail.Status != "passed" ||
					len(detail.Nodes) != test.count || len(detail.Values) != test.count {
					b.Fatalf("detail: %d nodes, %d values, status %q: %v", len(detail.Nodes), len(detail.Values), detail.Status, err)
				}
			})
		}

		b.Run("logs", func(b *testing.B) {
			db, handler := open(b)
			const batch = 100
			logs := make([]runs.Log, batch)
			for i := 0; i < n; i += batch {
				for j := range logs {
					logs[j] = runs.Log{ID: engine.ID(i + j + 1), Stream: "stdout", Text: fmt.Sprintf("CC unit%d.c\n", i+j)}
				}
				if err := db.AppendLogs(b.Context(), "build", logs); err != nil {
					b.Fatal(err)
				}
			}
			// In this empty database SQLite assigns consecutive log cursors from 1.
			for _, after := range []int{0, n/batch - 1} {
				b.Run(fmt.Sprintf("lines=%d", n-after*batch), func(b *testing.B) {
					body := dashboardResponse(b, handler, fmt.Sprintf("/api/logs?id=build&after=%d", after))
					var page runs.LogPage
					if err := json.Unmarshal(body, &page); err != nil || len(page.Logs) != n-after*batch || page.Cursor != int64(n/batch) {
						b.Fatalf("logs: %d lines, cursor %d: %v", len(page.Logs), page.Cursor, err)
					}
				})
			}
		})
	})
}

func seedTrace(b testing.TB, db *history.SQLite, n int) {
	run := engine.Run{
		History: db, ID: "build", Definition: "bench", Parallelism: 4,
		Steps: engine.Registry{"compile": func(_ context.Context, in json.RawMessage) (engine.Result, error) {
			return engine.Result{Output: in}, nil
		}},
	}
	left := n
	_, err := run.Execute(b.Context(), func(results []engine.Result) (engine.Turn, error) {
		var turn engine.Turn
		if results == nil {
			for i := range n {
				id := engine.ID(i + 1)
				turn.Invocations = append(turn.Invocations, engine.Invocation{ID: id, Kind: "step", Name: "compile"})
				turn.Commands = append(turn.Commands, engine.Command{ID: id, Input: fmt.Appendf(nil, "%d", i)})
			}
		} else if left -= len(results); left == 0 {
			turn.Output = json.RawMessage("null")
		}
		return turn, nil
	})
	if err != nil {
		b.Fatal(err)
	}
}

// Time SQLite reads, projection and JSON encoding, not a network or browser.
func dashboardResponse(b *testing.B, handler http.Handler, path string) []byte {
	req := httptest.NewRequestWithContext(b.Context(), http.MethodGet, "http://localhost"+path, nil)
	var body bytes.Buffer
	b.ReportAllocs()
	for b.Loop() {
		body.Reset()
		w := &httptest.ResponseRecorder{Body: &body}
		handler.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			b.Fatalf("%s: %d %s", path, w.Code, w.Body)
		}
	}
	b.ReportMetric(float64(body.Len()), "response-B/op")
	return body.Bytes()
}
