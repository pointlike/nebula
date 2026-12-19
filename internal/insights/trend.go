package insights

import (
	"fmt"
	"slices"
)

// ScanStats is newest first. Bound the evidence per pipeline; a burst of
// short failures should not make successful runs appear faster. Compare
// equal cohorts and require an absolute as well as a relative change.
type trend struct {
	decided, failures, successes int
	durations                    [10]int64
}

func (t *trend) add(r Run) {
	if t.decided < 10 && (r.Status == "passed" || r.Status == "failed") {
		t.decided++
		if r.Status == "failed" {
			t.failures++
		}
	}
	if r.Status == "passed" && t.successes < len(t.durations) {
		t.durations[t.successes] = r.DurationUs
		t.successes++
	}
}

func regression(now, before int64) bool {
	return before > 0 && now-before >= 100_000 && float64(now) >= float64(before)*1.3
}

func (t trend) alerts(p pipelineKey, list []Alert) []Alert {
	name := p.pipeline
	if p.project != "" {
		name = p.project + "/" + name
	}
	if t.decided == 10 && t.failures >= 2 {
		list = append(list, Alert{"failures", fmt.Sprintf("%s: %d of the last 10 completed, non-canceled runs failed.", name, t.failures)})
	}
	if t.successes == len(t.durations) {
		slices.Sort(t.durations[:5])
		slices.Sort(t.durations[5:])
		now, before := t.durations[2], t.durations[7]
		if regression(now, before) {
			list = append(list, Alert{"regression", fmt.Sprintf("%s: median duration increased %.0f%% over the previous five successful runs.", name, 100*float64(now-before)/float64(before))})
		}
	}
	return list
}
