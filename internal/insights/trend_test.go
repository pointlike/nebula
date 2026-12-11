package insights

import "testing"

func TestTrendSeparatesFailedAndSuccessfulRuns(t *testing.T) {
	var tr trend
	for _, status := range []string{"failed", "canceled", "failed"} {
		tr.add(Run{Status: status, StartedAt: 1})
	}
	for _, d := range []int64{2, 1, 2, 1, 2, 1, 1, 1, 300, 1} {
		tr.add(Run{Status: "passed", DurationUs: d * 1_000_000, StartedAt: 1})
	}
	alerts := tr.alerts(pipelineKey{"demo", "job"}, nil)
	if len(alerts) != 2 || alerts[0].Kind != "failures" || alerts[1].Kind != "regression" {
		t.Fatal(alerts)
	}
}
