package prometheus

import (
	"bufio"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"nebula/internal/scheduler"
	"nebula/internal/telemetry"
)

func TestScrape(t *testing.T) {
	m := telemetry.New()
	m.HTTP.Requests.Add(2)
	m.HTTP.Duration.Observe(250 * time.Millisecond)
	m.HTTP.Duration.Observe(2 * time.Hour)
	s := scheduler.New(scheduler.Config{Queues: map[string]scheduler.Queue{"private-queue": {}}})
	if err := s.Begin("private-run", scheduler.Policy{Queue: "private-queue"}); err != nil {
		t.Fatal(err)
	}
	c, err := s.Open(t.Context(), "private-run", 0)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if err := c.Submit([]scheduler.Request{{Handler: "private-handler"}}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	h := Handler(func() telemetry.Snapshot {
		calls++
		return m.Snapshot(s)
	})
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if calls != 1 || w.Code != http.StatusOK || w.Header().Get("Content-Type") != "text/plain; version=0.0.4; charset=utf-8" {
		t.Fatalf("scrape: %d calls, status %d, headers %v", calls, w.Code, w.Header())
	}
	body := w.Body.String()
	for _, line := range []string{
		"# TYPE nebula_http_requests_total counter",
		"nebula_http_requests_total 2",
		"# TYPE nebula_http_duration_seconds histogram",
		`nebula_http_duration_seconds_bucket{le="0.1"} 0`,
		`nebula_http_duration_seconds_bucket{le="0.25"} 1`,
		`nebula_http_duration_seconds_bucket{le="+Inf"} 2`,
		"nebula_http_duration_seconds_sum 7200.25",
		"nebula_http_duration_seconds_count 2",
		"# TYPE nebula_scheduler_blocked gauge",
		`nebula_scheduler_blocked{reason="no_agent"} 1`,
	} {
		if !strings.Contains(body, "\n"+line+"\n") {
			t.Errorf("missing exposition line %q", line)
		}
	}
	if strings.Contains(body, "private-") || !strings.HasSuffix(body, "\n") {
		t.Fatal("leaked identifiers or missing final newline")
	}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(strings.TrimSuffix(body, "\n"), "\n") {
		key, _, _ := strings.Cut(line, " ")
		if key == "#" {
			fields := strings.Fields(line)
			key = fields[1] + " " + fields[2]
		}
		if seen[key] {
			t.Fatalf("duplicate metadata or sample: %s", line)
		}
		seen[key] = true
	}
}

func TestEscaping(t *testing.T) {
	var out strings.Builder
	e := exposition{w: bufio.NewWriter(&out)}
	e.sample("test", "a\\b\n\"c\"", "gauge", map[string]string{"value": "a\\b\n\"c\"", "name": "sample"}, 1)
	if err := e.w.Flush(); err != nil {
		t.Fatal(err)
	}
	const want = `# HELP test a\\b\n"c"
# TYPE test gauge
test{name="sample",value="a\\b\n\"c\""} 1
`
	if out.String() != want {
		t.Fatalf("got %q, want %q", out.String(), want)
	}
}

func BenchmarkScrape(b *testing.B) {
	m := telemetry.New()
	s := scheduler.New(scheduler.Config{})
	h := Handler(func() telemetry.Snapshot { return m.Snapshot(s) })
	r := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	w := httptest.NewRecorder()
	w.Body = nil // Discard response bytes without buffering another copy.
	b.ReportAllocs()
	for b.Loop() {
		h.ServeHTTP(w, r)
	}
}
