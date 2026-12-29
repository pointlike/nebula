//go:build unix

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

func (r *run) performance(c *check) error {
	args := []string{"run", "./benchmarks/cmd/bench", "--json", "--only", "mixed,events,scheduler,logs"}
	samples := 1
	if r.name != "smoke" {
		samples = 5
		args[len(args)-1] += ",history,insights,dashboard"
		args = append(args,
			"--compare", r.report.Baseline, "--samples", "5", "--iterations", "5")
	}
	data, err := r.command("", nil, "go", args...)
	return errors.Join(err, score(data, samples, r.report.Baseline, c.Metrics))
}

type sample struct {
	Results map[string]map[string]float64 `json:"results"`
	PeakKiB int64                         `json:"peakRSSKiB"`
}

// Read the native runner's raw samples. Keep whole-operation regressions
// separate from endpoint and grant latency measured within a burst.
func score(data []byte, n int, baseline string, m map[string]float64) error {
	var b struct {
		Baseline string
		Suites   []struct {
			Suite           string
			Current, Before []sample
		}
	}
	if err := json.Unmarshal(data, &b); err != nil || b.Baseline != baseline {
		return errors.New("invalid or missing benchmark report")
	}
	suites := map[string][]sample{}
	var failures []error
	for _, s := range b.Suites {
		if len(s.Current) != n || len(s.Current[0].Results) == 0 || suites[s.Suite] != nil {
			return fmt.Errorf("invalid %s samples", s.Suite)
		}
		suites[s.Suite] = s.Current
		for _, sample := range s.Current {
			if sample.PeakKiB > 0 {
				m["peak_rss_kib"] = max(m["peak_rss_kib"], float64(sample.PeakKiB))
			}
		}
		if baseline != "" {
			if len(s.Before) != n {
				return fmt.Errorf("missing %s control samples", s.Suite)
			}
			for name := range s.Current[0].Results {
				a, b := median(s.Current, name, "ns/op"), median(s.Before, name, "ns/op")
				if a <= 0 || b <= 0 {
					return fmt.Errorf("invalid benchmark %s", name)
				}
				change := 100 * (a - b) / b
				m[name+" change_pct"] = change
				if change > 25 {
					failures = append(failures, fmt.Errorf("%s +%.1f%% above baseline", name, change))
				}
			}
		}
	}
	for _, t := range []struct {
		suite, name, unit, key string
		divisor, limit         float64
	}{
		{"events", "EventSubscribers", "pages/op", "subscriber_page_reads", 1, 1},
		{"logs", "LogTail", "ns/op", "tail_ms", 1e6, 50},
		{"mixed", "Mixed/clients=8", "runs/s", "mixed_runs_per_second", 1, 0},
		{"mixed", "Mixed/clients=8", "p95-history-ms", "history_p95_ms", 1, 100},
		{"mixed", "Mixed/clients=8", "p95-detail-ms", "detail_p95_ms", 1, 200},
		{"mixed", "Mixed/clients=8", "p95-logs-ms", "logs_p95_ms", 1, 50},
		{"scheduler", "PriorityBacklog/ready=10000", "ns/short-grant", "priority_grant_us", 1e3, 0},
		{"history", "HistoryStatus/passed", "ns/op", "passed_history_ms", 1e6, 100},
		{"insights", "ExploreMetrics", "ns/op", "explore_ms", 1e6, 500},
		{"dashboard", "InsightsHTTP/ExplorePrevious", "ns/op", "insights_http_ms", 1e6, 500},
	} {
		if baseline == "" && (t.suite == "history" || t.suite == "insights" || t.suite == "dashboard") {
			continue
		}
		value := median(suites[t.suite], t.name, t.unit) / t.divisor
		if value <= 0 {
			return fmt.Errorf("missing metric %s", t.key)
		}
		m[t.key] = value
		if t.limit > 0 && value > t.limit {
			failures = append(failures, fmt.Errorf("%s %.2f exceeds %g", t.key, value, t.limit))
		}
	}
	return errors.Join(failures...)
}

func median(set []sample, name, unit string) float64 {
	var a []float64
	for _, s := range set {
		x, ok := s.Results[name][unit]
		if !ok {
			return 0
		}
		a = append(a, x)
	}
	if len(a) == 0 {
		return 0
	}
	slices.Sort(a)
	return a[len(a)/2]
}
