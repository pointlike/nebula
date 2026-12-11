package insights

import (
	"fmt"
	"math"
	"testing"
)

func TestRollupUsesIndividualSamplesAndDecidedOutcomes(t *testing.T) {
	r := newRollup(Query{From: 100, To: 200})
	for i := 100; i >= 1; i-- {
		a := Analysis{Run: Run{
			Identity: Identity{Pipeline: "job"}, Status: "passed", StartedAt: int64(i + 99), DurationUs: int64(i),
		}}
		if i == 100 {
			a.Status = "failed"
			a.Steps = []Step{{Name: "call", Status: "failed", DurationUs: 1_000, timed: true}}
		} else if i == 99 {
			a.Status = "canceled"
			for j := range 99 {
				a.Steps = append(a.Steps, Step{Name: "call", Status: "passed", DurationUs: int64(j), timed: true})
			}
			// A blocked step has a status but no observed latency.
			a.Steps = append(a.Steps, Step{Name: "call", Status: "blocked"})
		}
		r.add(project(a))
	}
	o := r.overview()
	if o.Totals.Count != 100 || o.Totals.P50Us != 50 || o.Totals.P95Us != 95 || o.Totals.P99Us != 99 ||
		o.Totals.Passed != 98 || o.Totals.Failed != 1 || o.Totals.Canceled != 1 || *o.Totals.SuccessRate != 98.0/99 {
		t.Fatalf("totals: %+v", o.Totals)
	}
	if len(o.Series) != 50 || o.Series[0].At != 100 || o.Series[49].Count != 2 || o.Series[49].P95Us != 100 ||
		o.Series[49].SuccessRate == nil || *o.Series[49].SuccessRate != 0 || o.Pipelines[0].P95Us != 95 {
		t.Fatalf("series: %+v", o.Series)
	}
	step := o.Steps[0]
	if step.P50Us != 49 || step.P95Us != 94 || step.P99Us != 98 || step.Blocked != 1 || step.Count != 101 {
		t.Fatalf("step: %+v", step)
	}
	if len(o.Recent) != 20 || o.Recent[0].StartedAt != 199 || o.Totals.CPUUs != nil {
		t.Fatalf("recent: %+v", o.Recent)
	}
}

func TestRollupBoundsAndDeterministicOrdering(t *testing.T) {
	r := newRollup(Query{To: math.MaxInt64})
	for i := range 100 {
		name := fmt.Sprintf("job-%02d", i)
		a := Analysis{
			Run:   Run{Identity: Identity{Pipeline: name}, StartedAt: math.MaxInt64 - 1, Status: "canceled"},
			Steps: []Step{{Name: name, Status: "canceled", Work: Work{ExecutionUs: int64(i)}}},
		}
		r.add(project(a))
	}
	o := r.overview()
	if len(o.Series) != 60 || o.Series[59].Count != 100 || o.Totals.SuccessRate != nil ||
		len(o.Pipelines) != 20 || o.Pipelines[0].Pipeline != "job-00" || len(o.Steps) != 20 || o.Steps[0].Name != "job-99" {
		t.Fatalf("rollup: %+v", o)
	}
}
