package otlp

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"nebula/internal/telemetry"
)

func TestHistogramWireFormat(t *testing.T) {
	m := telemetry.New()
	for _, d := range []time.Duration{time.Microsecond, 3 * time.Millisecond, 24 * time.Hour} {
		m.Runs.Duration.Observe(d)
	}
	metrics := encodeMetrics(m.Snapshot(nil), time.Unix(1, 0), time.Unix(10, 0))
	for _, metric := range metrics {
		if metric["histogram"] == nil {
			continue
		}
		point := metric["histogram"].(object)["dataPoints"].([]object)[0]
		if point["count"] != "3" {
			continue
		}
		counts := point["bucketCounts"].([]string)
		bounds := point["explicitBounds"].([]float64)
		if len(counts) != len(bounds)+1 || len(bounds) == 0 || counts[len(bounds)] != "1" {
			t.Fatalf("invalid bucket layout: %+v", point)
		}
		total := 0
		for _, v := range counts {
			count, err := strconv.Atoi(v)
			if err != nil {
				t.Fatal(err)
			}
			total += count
		}
		if total != 3 || point["startTimeUnixNano"] != "1000000000" || point["timeUnixNano"] != "10000000000" {
			t.Fatal(point)
		}
		return
	}
	t.Fatal("missing duration histogram")
}

func TestApplicationHistogramSeriesStaySeparate(t *testing.T) {
	var app telemetry.Application
	for _, platform := range []string{"linux", "bsd", "linux"} {
		app.Record("histogram", "build", 3, map[string]string{"os": platform})
	}
	s := telemetry.New().Snapshot(nil)
	s.Application = app.Snapshot()
	for _, metric := range encodeMetrics(s, time.Unix(1, 0), time.Unix(2, 0)) {
		if metric["name"] != "nebula_app_histogram" {
			continue
		}
		points := metric["histogram"].(object)["dataPoints"].([]object)
		want := map[string]string{"linux": "2", "bsd": "1"}
		for _, p := range points {
			var platform string
			for _, a := range p["attributes"].([]object) {
				if a["key"] == "tag_os" {
					platform = a["value"].(object)["stringValue"].(string)
				}
			}
			if p["count"] != want[platform] || p["bucketCounts"].([]string)[5] != want[platform] {
				t.Fatal(p)
			}
			delete(want, platform)
		}
		if len(want) != 0 {
			t.Fatalf("missing series: %v", want)
		}
		return
	}
	t.Fatal("missing application histogram")
}

func TestTraceContextAcrossSegments(t *testing.T) {
	s := Span{Run: "durable", RunStart: 10, Segment: 1, Status: "waiting"}
	before, _ := encodeSpan(s)
	s.Segment, s.Status = 6, "passed"
	after, _ := encodeSpan(s)
	s.Invocation, s.Attempt = 2, 3
	attempt, _ := encodeSpan(s)
	parent := AttemptParent("durable", 10, 2, 3)
	if before["traceId"] != after["traceId"] || before["spanId"] == after["spanId"] ||
		attempt["parentSpanId"] != after["spanId"] || !validParent(parent) ||
		parent[3:35] != attempt["traceId"] || parent[36:52] != attempt["spanId"] {
		t.Fatal(before, after, attempt, parent)
	}
}

func TestExporterIsolation(t *testing.T) {
	var calls, drops atomic.Uint64
	redirect := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("followed collector redirect")
	}))
	defer redirect.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, err := io.ReadAll(r.Body)
		if r.URL.Path != "/v1/traces" || r.Header.Get("Content-Type") != "application/json" || err != nil ||
			!json.Valid(body) || !strings.Contains(string(body), `"resourceSpans"`) {
			t.Errorf("unexpected OTLP request: %s %s", r.URL, body)
		}
		http.Redirect(w, r, redirect.URL, 307)
	}))
	defer server.Close()
	for _, base := range []string{"http://example.org", "https://alice:pw@localhost", "https://localhost/?key=abc"} {
		if _, err := New(base, time.Second, nil, nil); err == nil {
			t.Fatal(base)
		}
	}
	e, err := New(server.URL, time.Second, nil, func(n uint64) { drops.Add(n) })
	if err != nil {
		t.Fatal(err)
	}
	s := Span{Run: "test", Segment: 1, Start: 20, End: 30, RunStart: 20, Status: "passed", Link: "00-0123456789abcdef0123456789abcdef-1234567890abcdef-01"}
	root, log := encodeSpan(s)
	s.Invocation = 3
	child, _ := encodeSpan(s)
	if root["links"] == nil || root["traceId"] != log["traceId"] || child["traceId"] != root["traceId"] || child["parentSpanId"] != root["spanId"] {
		t.Fatal(root, log, child)
	}
	e.post(t.Context(), "traces", []object{root, child}, 2)
	for range cap(e.records) + 1 {
		e.Record(s)
	}
	if calls.Load() != 1 || drops.Load() != 3 {
		t.Fatalf("requests=%d drops=%d", calls.Load(), drops.Load())
	}
}
