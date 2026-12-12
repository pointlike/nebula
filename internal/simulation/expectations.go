package simulation

import (
	"fmt"
	"strings"
	"time"
)

type durationCheck struct {
	op    string
	limit time.Duration
}

func parseCheck(name, expr string) (durationCheck, error) {
	if expr == "" {
		return durationCheck{}, nil
	}
	value := strings.TrimSpace(expr)
	op := "<="
	for _, prefix := range []string{"<=", ">=", "==", "<", ">", "="} {
		if rest, ok := strings.CutPrefix(value, prefix); ok {
			op, value = prefix, strings.TrimSpace(rest)
			break
		}
	}
	d, err := time.ParseDuration(value)
	if err != nil || d < 0 {
		return durationCheck{}, fmt.Errorf("invalid %s expectation %q: expected a duration comparison such as <30m", name, expr)
	}
	return durationCheck{op, d}, nil
}

func (c durationCheck) accepts(us int64) bool {
	d := time.Duration(us) * time.Microsecond
	switch c.op {
	case "<=":
		return d <= c.limit
	case "<":
		return d < c.limit
	case ">":
		return d > c.limit
	case ">=":
		return d >= c.limit
	default:
		return d == c.limit
	}
}

type assertions struct {
	Expectations
	p95, recovery durationCheck
}

func newAssertions(e Expectations) (assertions, error) {
	p95, err := parseCheck("p95Duration", e.P95Duration)
	if err != nil {
		return assertions{}, err
	}
	recovery, err := parseCheck("recoveryTime", e.RecoveryTime)
	return assertions{e, p95, recovery}, err
}

func (a assertions) violations(m Metrics) []string {
	var failures []string
	if a.P95Duration != "" {
		if m.Completed == 0 {
			failures = append(failures, "p95Duration: no completed runs")
		} else if !a.p95.accepts(m.P95Us) {
			failures = append(failures, fmt.Sprintf("p95Duration: %s does not satisfy %s", time.Duration(m.P95Us)*time.Microsecond, a.P95Duration))
		}
	}
	if a.RecoveryTime != "" {
		if m.Unrecovered {
			failures = append(failures, "recoveryTime: not recovered within the window")
		} else if !a.recovery.accepts(m.RecoveryUs) {
			failures = append(failures, fmt.Sprintf("recoveryTime: %s does not satisfy %s", time.Duration(m.RecoveryUs)*time.Microsecond, a.RecoveryTime))
		}
	}
	checkMax := func(name string, actual int, limit *int) {
		if limit != nil && actual > *limit {
			failures = append(failures, fmt.Sprintf("%s: %d exceeds %d", name, actual, *limit))
		}
	}
	checkMax("maxUnfinished", m.Unfinished, a.MaxUnfinished)
	checkMax("maxBacklog", m.MaxBacklog, a.MaxBacklog)
	checkMax("indeterminateRuns", m.Indeterminate, a.IndeterminateRuns)
	checkMax("failedRuns", m.Failed, a.FailedRuns)
	if a.MinThroughput != nil && m.Throughput < *a.MinThroughput {
		failures = append(failures, fmt.Sprintf("minThroughput: %g below %g runs/hour", m.Throughput, *a.MinThroughput))
	}
	return failures
}
