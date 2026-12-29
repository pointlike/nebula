package insights

import (
	"fmt"
	"slices"
	"testing"

	"nebula/internal/engine"
)

func successfulRuns(change func(int, *Analysis)) []Projection {
	var rows []Projection
	for i := range 10 {
		a := Analysis{Run: Run{
			ID: fmt.Sprintf("ok-%d", i), Identity: Identity{Project: "a", Pipeline: "job"},
			Status: "passed", StartedAt: int64(100 - i), DurationUs: 1_000_000,
		}}
		change(i, &a)
		rows = append(rows, project(a))
	}
	return rows
}

func findingsFor(t *testing.T, rows []Projection) []Finding {
	t.Helper()
	report, err := (Service{Store: &projectionStore{rows: rows}}).Explore(t.Context(), Query{To: 200}, false)
	if err != nil {
		t.Fatal(err)
	}
	return report.Findings
}

func TestExploreFindingCohortsAndChanges(t *testing.T) {
	passed := successfulRuns(func(i int, a *Analysis) {
		a.DurationUs = []int64{9_000_000, 1_300_000, 1_300_000, 1_100_000, 1_000_000, 1, 1_000_000, 1_000_000, 1_000_000, 9_000_000}[i]
		request, peak := int64(200), int64(160)
		a.QueueUs = 10_000_000
		if i < 5 {
			request, peak, a.QueueUs = 100, 90, 15_000_000
		}
		if i < 2 {
			a.Retries = 1
		}
		a.Steps = []Step{
			{ID: 1, Name: "test", Status: "passed", Attempts: 1, Timed: true, memoryRequest: 1000, Work: Work{ExecutionUs: 21, PeakMemoryBytes: new(int64(300))}},
			{ID: 2, Name: "test", Status: "passed", Attempts: 1, Timed: true, memoryRequest: request,
				Work: Work{ExecutionUs: 45, QueueUs: a.QueueUs, Retries: a.Retries, PeakMemoryBytes: &peak}},
		}
		if i >= 5 {
			a.Steps[1].ExecutionUs = 5
		}
		for j, delta := range []int64{5, 20, -100, 20, 1} {
			value := int64(100)
			if i < 5 {
				value += delta
			}
			a.Steps = append(a.Steps, Step{ID: engine.ID(j + 3), Name: fmt.Sprintf("step%d", j), Status: "passed", Attempts: 1, Timed: true, Work: Work{ExecutionUs: value}})
		}
		// A new step has no matched comparison in the preceding cohort.
		if i != 9 {
			a.Steps = append(a.Steps, Step{ID: 8, Name: "new", Status: "passed", Attempts: 1, Timed: true, Work: Work{ExecutionUs: a.DurationUs}})
		}
	})
	var rows []Projection
	for i := range 16 {
		status := "canceled"
		if i == 1 || i == 10 {
			status = "failed"
		}
		rows = append(rows, project(Analysis{
			Run: Run{ID: fmt.Sprintf("other-%d", i), Identity: passed[0].Identity, StartedAt: int64(150 - i), Status: status},
			Steps: []Step{
				{ID: 1, Name: "test", Status: "passed"},
				{ID: 5, Name: "test", Status: "failed"},
				{ID: 6, Name: "test", Status: "failed"},
			},
		}))
	}
	rows = append(rows, passed...)
	if partial := findingsFor(t, rows[:23]); len(partial) != 0 {
		t.Fatalf("incomplete decisions: %+v", partial)
	}
	if partial := findingsFor(t, rows[:24]); len(partial) != 1 || partial[0].Kind != "failures" {
		t.Fatalf("incomplete successes: %+v", partial)
	}
	fs := findingsFor(t, rows)
	var kinds []string
	for _, f := range fs {
		kinds = append(kinds, f.Kind)
		if f.Project != "a" || f.Pipeline != "job" {
			t.Fatalf("scope: %+v", f)
		}
		for _, c := range f.Changes {
			if c.ID != f.Recent.Example || c.Invocation == 0 {
				t.Fatalf("example: %+v", f)
			}
		}
	}
	if !slices.Equal(kinds, []string{"duration", "failures", "retries", "queue", "memory"}) {
		t.Fatalf("findings: %+v", fs)
	}
	d, f, r, q, m := fs[0], fs[1], fs[2], fs[3], fs[4]
	if d.Recent.Value != 1_300_000 || d.Recent.Example != "ok-1" || d.Previous.Value != 1_000_000 || d.Previous.Example != "ok-6" ||
		d.Recent.Samples[0].ID != "ok-0" || d.Recent.Samples[0].Value != 9_000_000 || d.Previous.Samples[4].ID != "ok-9" {
		t.Fatalf("duration: %+v", d)
	}
	if len(d.Changes) != 4 || d.Changes[0].Name != "step2" || d.Changes[0].Now != 0 || d.Changes[0].Before != 100 ||
		d.Changes[1].Name != "test" || d.Changes[1].Before != 26 || d.Changes[1].Now != 66 ||
		d.Changes[2].Name != "step1" || d.Changes[3].Name != "step3" {
		t.Fatalf("ordered changes: %+v", d.Changes)
	}
	if f.Previous != nil || f.Recent.Value != 2 || f.Recent.Example != "other-1" || len(f.Recent.Samples) != 10 ||
		f.Recent.Samples[9].ID != "ok-7" || len(f.Changes) != 1 || f.Changes[0].Now != 2 || f.Changes[0].Invocation != 5 {
		t.Fatalf("failures: %+v", f)
	}
	if r.Recent.Value != 2 || r.Previous.Value != 0 || r.Recent.Example != "ok-0" || r.Changes[0].Now != 2 ||
		q.Recent.Value != 15_000_000 || q.Previous.Value != 10_000_000 || q.Changes[0].Name != "test" ||
		m.Recent.Value != 90 || m.Previous.Value != 80 || m.Name != "test" || m.Changes[0].Invocation != 2 {
		t.Fatalf("work findings: %+v", fs[2:])
	}
}

func TestExploreFindingsRequireMaterialRepeatedEvidence(t *testing.T) {
	for _, tc := range []struct {
		before, now int64
		want        bool
	}{{0, 1_000_000, false}, {1_000_000, 1_299_999, false}, {100_000, 199_999, false}, {100_000, 200_000, true}} {
		rows := successfulRuns(func(i int, a *Analysis) {
			a.DurationUs = tc.before
			a.QueueUs = 13_000_000
			peak := int64(90)
			if i < 5 {
				a.DurationUs, a.QueueUs, peak = tc.now, 18_000_000, 95
			}
			if i == 0 {
				a.Retries = 4
			}
			a.Steps = []Step{{Name: "step", Attempts: 1, Status: "passed", memoryRequest: 100, Work: Work{PeakMemoryBytes: &peak}}}
		})
		f := findingsFor(t, rows)
		if tc.want && (len(f) != 1 || f[0].Kind != "duration") || !tc.want && len(f) > 0 {
			t.Errorf("before=%d now=%d: %+v", tc.before, tc.now, f)
		}
	}
	for _, missing := range []string{"measurement", "request", "attempt"} {
		rows := successfulRuns(func(i int, a *Analysis) {
			s := Step{Name: "step", Attempts: 1, Status: "passed", memoryRequest: 100, Work: Work{PeakMemoryBytes: new(int64(80))}}
			if i < 5 {
				s.PeakMemoryBytes = new(int64(92))
			}
			if i == 0 {
				switch missing {
				case "measurement":
					s.PeakMemoryBytes = nil
				case "request":
					s.memoryRequest = 0
				case "attempt":
					s.Attempts = 0
				}
			}
			a.Steps = []Step{s}
		})
		if f := findingsFor(t, rows); len(f) > 0 {
			t.Errorf("missing %s: %+v", missing, f)
		}
	}
}

func TestDurationImprovement(t *testing.T) {
	for _, tc := range []struct {
		before, now int64
		want        bool
	}{
		{1_000_000, 700_000, true}, {1_000_000, 700_001, false},
		{333_340, 233_338, true}, // exactly 30%, even when 0.7 * before rounds down
		{200_000, 100_001, false}, {200_000, 100_000, true},
	} {
		rows := successfulRuns(func(i int, a *Analysis) {
			a.DurationUs = tc.before
			if i < 5 {
				a.DurationUs = tc.now
			}
			if i == 0 {
				a.DurationUs = 0 // An outlier must not be used as the example.
			}
			a.Steps = []Step{{ID: 2, Name: "build", Attempts: 1, Status: "passed", Timed: true, Work: Work{ExecutionUs: a.DurationUs}}}
		})
		fs := findingsFor(t, rows)
		if !tc.want && len(fs) == 0 {
			continue
		}
		if !tc.want || len(fs) != 1 || fs[0].Kind != "improvement" || fs[0].Previous == nil ||
			fs[0].Recent.Example != "ok-1" || fs[0].Previous.Example != "ok-5" || len(fs[0].Changes) != 1 ||
			fs[0].Changes[0] != (StepChange{Name: "build", Now: float64(tc.now), Before: float64(tc.before), ID: "ok-1", Invocation: 2}) {
			t.Errorf("before=%d now=%d: %+v", tc.before, tc.now, fs)
		}
	}
}

func TestExploreEachPressureFindingLinksToItsMedianRun(t *testing.T) {
	rows := successfulRuns(func(i int, a *Analysis) {
		for j, name := range []string{"a", "b", "c"} {
			peak := int64(60)
			if i < 5 {
				peak = int64(90 + (i+j)%5)
			}
			a.Steps = append(a.Steps, Step{
				Name: name, ID: engine.ID(10*i + j + 1), Status: "passed", Attempts: 1,
				memoryRequest: 100, Work: Work{PeakMemoryBytes: &peak},
			})
		}
	})
	fs := findingsFor(t, rows)
	if len(fs) != 3 {
		t.Fatalf("findings: %+v", fs)
	}
	for i, f := range fs {
		if f.Name != []string{"a", "b", "c"}[i] || f.Recent.Example != rows[2-i].ID || len(f.Changes) != 3 {
			t.Fatalf("pressure: %+v", f)
		}
		for _, change := range f.Changes {
			if change.ID != f.Recent.Example || change.Invocation != rows[2-i].Steps[change.Name].Invocation {
				t.Fatalf("wrong link: %+v", change)
			}
		}
	}
}
