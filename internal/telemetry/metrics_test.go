package telemetry_test

import (
	"encoding/json"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"nebula/internal/scheduler"
	"nebula/internal/telemetry"
)

func TestDurationBoundaries(t *testing.T) {
	var h telemetry.Histogram
	for _, d := range []time.Duration{-time.Second, 0, time.Microsecond, time.Microsecond + 1, time.Second, 2 * time.Hour} {
		h.Observe(d)
	}
	first := h.Snapshot()
	if first.Count != 6 || math.Abs(first.SumSeconds-7201.000002001) > 1e-10 {
		t.Fatalf("unexpected count or sum: %+v", first)
	}
	if first.Buckets[0] != (telemetry.Bucket{LE: 1e-6, Count: 3}) ||
		first.Buckets[1].Count != 4 || first.Buckets[len(first.Buckets)-1].Count != 5 {
		t.Fatalf("buckets were not inclusive and cumulative: %+v", first.Buckets)
	}
	for range 3 {
		h.Observe(time.Duration(math.MaxInt64))
	}
	if next := h.Snapshot(); next.Count != 9 || next.SumSeconds < 2.7e10 || first.Buckets[0].Count != 3 {
		t.Fatalf("long duration accounting: %+v", next)
	}
}

func TestConcurrentObservation(t *testing.T) {
	m := telemetry.New()
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			for range 1000 {
				m.Steps.Attempts.Add(1)
				m.Steps.Duration.Observe(time.Duration(i+1) * 500 * time.Millisecond)
			}
		})
	}
	var last uint64
	for range 50 {
		h := m.Snapshot(nil).Steps.Duration
		if h.Count < last {
			t.Fatal("cumulative count decreased")
		}
		last = h.Count
		var prev uint64
		for _, b := range h.Buckets {
			if b.Count < prev || b.Count > h.Count {
				t.Fatalf("inconsistent cumulative buckets: %+v", h)
			}
			prev = b.Count
		}
	}
	wg.Wait()
	got := m.Snapshot(nil).Steps
	if got.Attempts != 8000 || got.Duration.Count != 8000 || got.Duration.SumSeconds != 18000 {
		t.Fatalf("lost observations: %+v", got)
	}
	if fresh := telemetry.New().Snapshot(nil); fresh.Steps.Attempts != 0 || fresh.Steps.Duration.Count != 0 {
		t.Fatal("instances share counters")
	}
}

func TestSnapshotAndVisit(t *testing.T) {
	s := scheduler.New(scheduler.Config{})
	if err := s.Register(scheduler.Agent{ID: "private-agent", Handlers: []string{"private-handler"}}); err != nil {
		t.Fatal(err)
	}
	m := telemetry.New()
	m.Runs.Started.Add(2)
	m.Runs.Waiting.Store(1)
	m.Sources.PendingBytes.Store(1234)
	m.Steps.PassedLogical.Add(3)
	m.Storage.ArtifactTime.Observe(250 * time.Millisecond)
	m.DeliveryLag.Observe(3 * time.Second)
	m.ReplayedEvents.Add(7)
	m.Dropped.Add(4)
	snap := m.Snapshot(s)
	m.Runs.Started.Add(10)
	m.Storage.ArtifactTime.Observe(time.Second)
	if snap.Runtime.Goroutines == 0 || snap.Runtime.HeapBytes == 0 || snap.Runtime.GOMAXPROCS == 0 {
		t.Fatalf("missing runtime data: %+v", snap.Runtime)
	}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "private-") || !strings.Contains(string(data), `"pendingBytes":1234`) {
		t.Fatalf("unexpected snapshot: %s", data)
	}
	var decoded telemetry.Snapshot
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{
		"nebula_runs_started_total":                    2,
		"nebula_runs_waiting":                          1,
		"nebula_steps_passed_logical_total":            3,
		"nebula_sources_pending_bytes":                 1234,
		"nebula_storage_artifact_duration_seconds_sum": 0.25,
		"nebula_delivery_lag_seconds_count":            1,
		"nebula_replayed_events_total":                 7,
		"nebula_telemetry_dropped_total":               4,
		"nebula_scheduler_agents":                      1,
	}
	decoded.Visit(func(name, help, kind string, labels map[string]string, value float64) {
		if !strings.HasPrefix(name, "nebula_") || help == "" || math.IsNaN(value) || math.IsInf(value, 0) {
			t.Fatalf("invalid sample: %s %s %f", name, help, value)
		}
		switch kind {
		case "counter":
			if !strings.HasSuffix(name, "_total") {
				t.Fatalf("invalid counter: %s", name)
			}
		case "gauge", "histogram":
		default:
			t.Fatalf("invalid kind: %s", kind)
		}
		for label := range labels {
			if label != "le" && label != "reason" {
				t.Fatalf("unexpected label on %s: %s", name, label)
			}
		}
		if expected, ok := want[name]; ok {
			if value != expected {
				t.Errorf("%s = %v, want %v", name, value, expected)
			}
			delete(want, name)
		}
	})
	if len(want) != 0 {
		t.Fatalf("missing series: %v", want)
	}
}

func BenchmarkObserve(b *testing.B) {
	var h telemetry.Histogram
	b.ReportAllocs()
	for b.Loop() {
		h.Observe(25 * time.Millisecond)
	}
}

func BenchmarkSnapshot(b *testing.B) {
	m := telemetry.New()
	s := scheduler.New(scheduler.Config{})
	b.ReportAllocs()
	for b.Loop() {
		m.Snapshot(s)
	}
}
