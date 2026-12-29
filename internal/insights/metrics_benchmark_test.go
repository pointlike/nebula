package insights

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"

	"nebula/internal/engine"
)

func fanOut(n int) traceStore {
	start := engine.Event{Kind: engine.Dispatched, At: 2}
	done := engine.Event{Kind: engine.Completed, At: int64(n + 50)}
	for i := range n {
		id := engine.ID(i + 1)
		start.Invocations = append(start.Invocations, engine.Invocation{ID: id, Kind: "step", Name: "test"})
		start.Attempts = append(start.Attempts, engine.Attempt{Invocation: id, Number: 1})
		at := int64(i + 3)
		done.Results = append(done.Results, engine.Result{Invocation: id, Attempt: 1,
			Output: []byte("null"), Timing: &engine.Timing{StartedAt: at, EndedAt: at + 40},
			Cache: &engine.CacheInfo{Status: "miss"}})
	}
	return traceStore{events: []engine.Event{
		{Kind: engine.Started, At: 1}, start, done, {Kind: engine.Finished, At: done.At + 1},
	}}
}

func BenchmarkIndexMetrics(b *testing.B) {
	service := Service{Store: fanOut(200)}
	b.ReportAllocs()
	for b.Loop() {
		p, err := service.Project(b.Context(), "test")
		if err != nil || p.Metrics.Misses != 200 {
			b.Fatal(err)
		}
	}
}

// Mirror projection decoding without database I/O. There are 1,000 current
// runs and 1,000 previous runs decoded as Run alone.
type metricCursor struct {
	Store
	rows [][]byte
}

func (c metricCursor) ScanStats(_ context.Context, q Query, visit func(Projection)) error {
	var p Projection
	for at := q.To - 1; at >= q.From; at-- {
		if err := p.Decode(c.rows[at], at >= q.StepsFrom); err != nil {
			return err
		}
		visit(p)
	}
	return nil
}

func BenchmarkExploreMetrics(b *testing.B) {
	benchmarkExploreMetrics(b, 20)
}

func BenchmarkExploreFanOut(b *testing.B) {
	for _, calls := range []int{1, 200} {
		b.Run("calls="+strconv.Itoa(calls), func(b *testing.B) {
			benchmarkExploreMetrics(b, calls)
		})
	}
}

func benchmarkExploreMetrics(b *testing.B, calls int) {
	cursor := metricCursor{rows: make([][]byte, 2000)}
	p := indexTrace(b, fanOut(calls).events...)
	for i := range cursor.rows {
		p.ID, p.StartedAt = strconv.Itoa(i), int64(i)
		data, err := json.Marshal(p)
		if err != nil {
			b.Fatal(err)
		}
		cursor.rows[i] = data
	}
	service := Service{Store: cursor}
	b.ReportAllocs()
	for b.Loop() {
		r, err := service.Explore(b.Context(), Query{From: 1000, To: 2000}, true)
		if err != nil || r.Totals.Count != 1000 || r.Steps[0].Timed != 1000*calls ||
			r.Steps[0].P99Us != 40 || *r.Steps[0].P95QueueUs != int64((95*calls+99)/100) ||
			*r.Pipelines[0].Previous.CacheMisses != 1000*calls {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(len(cursor.rows[1999])), "bytes/projection")
}
