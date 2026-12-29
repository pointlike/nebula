//go:build unix

package main

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net"
	"strings"
	"testing"
	"time"
)

func TestProfiles(t *testing.T) {
	for name, duration := range map[string]time.Duration{
		"smoke": 3 * time.Second, "standard": 10 * time.Minute,
		"extended": 90 * time.Minute, "soak": 24 * time.Hour,
	} {
		p, err := selectProfile(name)
		if err != nil || p.name != name || p.stability != duration || p.deadline <= duration {
			t.Fatal(p, err)
		}
	}
	if _, err := selectProfile("long"); err == nil {
		t.Fatal("accepted unknown profile")
	}
}

func TestRequiredResults(t *testing.T) {
	const results = `{"Action":"output","Test":"TestFleet","Output":"    fleet_test.go:55: metric latency_ms=3.5\n"}
{"Action":"pass","Test":"TestFleet"}
`
	const complete = `{"Action":"pass"}`
	parse := func(events string) (check, error) {
		c := check{Metrics: make(map[string]float64)}
		err := checkTests([]byte(events), []string{"TestFleet"}, &c)
		return c, err
	}
	if c, err := parse(results + complete); err != nil || c.Metrics["latency_ms"] != 3.5 || len(c.Tests) != 1 {
		t.Fatal(c, err)
	}
	for _, data := range []string{
		complete, results, results + "{", results + `{"Action":"fail"}`,
		`{"Action":"skip","Test":"TestFleet/standby"}` + results + complete,
	} {
		if _, err := parse(data); err == nil {
			t.Fatalf("accepted %q", data)
		}
	}
	c, err := parse(`{"Action":"output","Test":"TestFleet","Output":"    fleet_test.go:99: secret=private"}
{"Action":"fail","Test":"TestFleet"}`)
	if err == nil || !strings.Contains(err.Error(), "fleet_test.go:99:") || strings.Contains(err.Error(), "private") || len(c.Metrics) != 0 {
		t.Fatal("unsafe or missing failure location")
	}
}

func TestStabilityEvidence(t *testing.T) {
	const stats = `{"Action":"output","Test":"TestStability","Output":"elapsed=1s cycles=1 resumes=2 grants=11 heap_bytes=600 resume_p95=1.5ms"}
{"Action":"output","Test":"TestStability","Output":"elapsed=2s cycles=2 resumes=4 grants=22 heap_bytes=500 resume_p95=300µs"}
{"Action":"pass","Test":"TestStability"}
{"Action":"pass"}`
	c := check{Metrics: make(map[string]float64)}
	if err := checkTests([]byte(stats), []string{"TestStability"}, &c); err != nil {
		t.Fatal(err)
	}
	if m := c.Metrics; m["peak_heap_bytes"] != 600 || m["heap_bytes"] != 500 || m["resume_p95_ms"] != 0.3 || m["elapsed_ms"] != 2000 {
		t.Fatal(m)
	}
}

func TestRestoreHandshake(t *testing.T) {
	t.Chdir(t.TempDir())
	for _, mode := range []string{"success", "failure", "omitted"} {
		r := run{ctx: t.Context(), dir: "."}
		called := false
		err := r.withRestore(func(context.Context) error {
			called = true
			if mode == "failure" {
				return errors.New("restore failed")
			}
			return nil
		}, func(path string) error {
			if mode == "omitted" {
				return nil
			}
			conn, err := net.DialTimeout("unix", path, time.Second)
			if err != nil {
				return err
			}
			defer conn.Close()
			if err := conn.SetDeadline(time.Now().Add(time.Second)); err != nil {
				return err
			}
			var ok bool
			if err := json.NewDecoder(conn).Decode(&ok); err != nil {
				return err
			}
			if !ok {
				return errors.New("missing successful restore")
			}
			return nil
		})
		if (err == nil) != (mode == "success") || called != (mode != "omitted") {
			t.Fatal(mode, err, called)
		}
	}
}

func TestBenchmarkGates(t *testing.T) {
	const data = `{"suites":[
{"suite":"events","current":[{"results":{"EventSubscribers":{"pages/op":1}}}]},
{"suite":"logs","current":[{"results":{"LogTail":{"ns/op":50000000}}}]},
{"suite":"mixed","current":[{"results":{"Mixed/clients=8":{"runs/s":20,"p95-history-ms":50,"p95-detail-ms":100,"p95-logs-ms":10}}}]},
{"suite":"scheduler","current":[{"results":{"PriorityBacklog/ready=10000":{"ns/short-grant":1234}}}]}
]}`
	m := map[string]float64{}
	if err := score([]byte(data), 1, "", m); err != nil || m["priority_grant_us"] != 1.234 {
		t.Fatal(m, err)
	}
	for _, input := range []string{
		strings.Replace(data, "50000000", "50000001", 1),
		strings.Replace(data, "pages/op", "other", 1),
		strings.Replace(data, "logs", "mixed", 1),
	} {
		if err := score([]byte(input), 1, "", m); err == nil {
			t.Fatal("accepted missing, duplicate or slow measurements")
		}
	}
	if score([]byte(data), 5, "", m) == nil || score([]byte(data), 1, "prior", m) == nil {
		t.Fatal("accepted missing samples or missing control")
	}
}

func TestPairedPerformanceGate(t *testing.T) {
	// Synthetic full-profile evidence exercises the gate without running
	// the release build or the larger workloads in a unit test.
	suites := map[string]map[string]map[string]float64{
		"events":    {"EventSubscribers": {"pages/op": 1}},
		"logs":      {"LogTail": {}},
		"mixed":     {"Mixed/clients=8": {"runs/s": 20, "p95-history-ms": 50, "p95-detail-ms": 100, "p95-logs-ms": 10}},
		"scheduler": {"PriorityBacklog/ready=10000": {"ns/short-grant": 1234}},
		"history":   {"HistoryStatus/passed": {}},
		"insights":  {"ExploreMetrics": {}},
		"dashboard": {"InsightsHTTP/ExplorePrevious": {}},
	}
	for _, ns := range []float64{125, 126} {
		var rows []map[string]any
		for name, results := range suites {
			var current, before []sample
			for _, value := range []float64{900, ns, 100, ns, ns} {
				m := make(map[string]map[string]float64)
				b := make(map[string]map[string]float64)
				for key, metrics := range results {
					m[key] = maps.Clone(metrics)
					m[key]["ns/op"] = value
					b[key] = map[string]float64{"ns/op": 100}
				}
				current = append(current, sample{Results: m})
				before = append(before, sample{Results: b})
			}
			rows = append(rows, map[string]any{"suite": name, "current": current, "before": before})
		}
		data, err := json.Marshal(map[string]any{"baseline": "base", "suites": rows})
		if err != nil {
			t.Fatal(err)
		}
		m := map[string]float64{}
		err = score(data, 5, "base", m)
		if (err != nil) != (ns > 125) || m["LogTail change_pct"] != ns-100 {
			t.Fatalf("median %v vs 100: %v, %v", ns, m, err)
		}
	}
}
