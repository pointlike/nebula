package dashboard_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/runs"
)

type observedStore struct {
	*history.Store
	reads atomic.Int64
}

func (s *observedStore) Page(ctx context.Context, q runs.PageQuery) (runs.Page, error) {
	s.reads.Add(1)
	return s.Store.Page(ctx, q)
}

// A burst of subscriptions to the same journal revision. Close on the
// first frame so this measures real snapshots without timing the poll delay.
func BenchmarkEventSubscribers(b *testing.B) {
	n := 8
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		n = 50
	}
	db, err := history.Open(b.Context(), filepath.Join(b.TempDir(), "history.db"))
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	store := &observedStore{Store: db}
	h := dashboard.Handler(runs.Service{Store: store}, "history.db")
	for i := range 50 {
		if err := db.Append(b.Context(), fmt.Sprint(i), 0, engine.Event{Kind: engine.Started, At: 1}); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportAllocs()
	for b.Loop() {
		// Invalidate the previous burst, even in a multi-iteration trial.
		if err := db.AppendLogs(b.Context(), "0", []runs.Log{{Text: "ready"}}); err != nil {
			b.Fatal(err)
		}
		var wg sync.WaitGroup
		for range n {
			wg.Go(func() {
				ctx, cancel := context.WithTimeout(b.Context(), 5*time.Second)
				defer cancel()
				w := streamWriter{httptest.NewRecorder(), cancel}
				r := httptest.NewRequestWithContext(ctx, http.MethodGet, "http://localhost/api/events?delta", nil)
				h.ServeHTTP(w, r)
				var p runs.Page
				data := strings.TrimPrefix(w.Body.String(), "data: ")
				if w.Code != 200 || json.Unmarshal([]byte(data), &p) != nil || len(p.Runs) != 50 || p.Runs[49].LogCursor == 0 {
					b.Error("incomplete event snapshot")
				}
			})
		}
		wg.Wait()
	}
	b.ReportMetric(float64(store.reads.Load())/float64(b.N), "pages/op")
	b.ReportMetric(float64(n), "clients/op")
}

// Seed repeated batches outside the timer. Measure the same cursor read
// from the tail, even when the underlying journal has a million lines.
func BenchmarkLogTail(b *testing.B) {
	batches := 100
	if os.Getenv("NEBULA_BENCH_SCALE") == "large" {
		batches = 10_000
	}
	path := filepath.Join(b.TempDir(), "history.db")
	db, err := history.Open(b.Context(), path)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	logs := make([]runs.Log, 100)
	for i := range logs {
		logs[i] = runs.Log{ID: 1, Attempt: 1, Stream: "stdout", Text: fmt.Sprintf("CC unit%d.c\n", i)}
	}
	if err := db.AppendLogs(b.Context(), "build", logs); err != nil {
		b.Fatal(err)
	}
	seed, err := sql.Open("sqlite", path)
	if err != nil {
		b.Fatal(err)
	}
	defer seed.Close()
	for left := batches - 1; left > 0; left -= 256 {
		_, err := seed.ExecContext(b.Context(), `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?)
			INSERT INTO logs(run,body) SELECT run,body FROM logs,n WHERE seq=1`, min(left, 256))
		if err != nil {
			b.Fatal(err)
		}
	}
	h := dashboard.Handler(runs.Service{Store: db}, path)
	body := dashboardResponse(b, h, fmt.Sprintf("/api/logs?id=build&after=%d", batches-1))
	var page runs.LogPage
	if json.Unmarshal(body, &page) != nil || page.Cursor != int64(batches) || len(page.Logs) != 100 || page.Logs[99] != logs[99] {
		b.Fatal("incorrect log tail")
	}
	b.ReportMetric(float64(batches*100), "lines")
}
