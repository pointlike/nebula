package insights

import (
	"context"
	"errors"
	"fmt"
	"testing"
)

func revisionRun(revision string, at int64, status string, duration int64) Projection {
	return Projection{Run: Run{
		Identity: Identity{Project: "acme", Pipeline: "ci", Revision: revision},
		ID:       fmt.Sprint(at), StartedAt: at, Status: status, DurationUs: duration,
	}}
}

func TestRevisionsOneWindow(t *testing.T) {
	q := Query{Project: "acme", Pipeline: "ci", From: 10, To: 20}
	s := &projectionStore{rows: []Projection{
		revisionRun("after", 20, "passed", 1),
		revisionRun("", 19, "passed", 1),
		revisionRun("other", 18, "passed", 1),
		revisionRun("other", 17, "passed", 1),
		revisionRun("new", 16, "failed", 8),
		revisionRun("new", 15, "passed", 0),
		revisionRun("old", 14, "canceled", 0),
		revisionRun("unrelated", 13, "passed", 1),
		revisionRun("old", 12, "canceled", 3),
		revisionRun("new", 10, "canceled", 20),
		revisionRun("old", 9, "passed", 100),
	}}
	s.rows[2].Project, s.rows[3].Pipeline = "other", "other"
	s.rows[5].Retries = 2
	for _, i := range []int{4, 5, 9} {
		s.rows[i].Metrics = &runMetrics{QueueUs: new(int64(0))}
	}
	s.rows[5].Metrics.Hits = 2
	s.rows[4].Steps = map[string]*Distribution{
		"ci/test": {Counters: Counters{Count: 3, Work: Work{ExecutionUs: 32}}, Durations: []int64{30, 0, 2}},
		"ci/new":  {Counters: Counters{Count: 1, Blocked: 1}},
	}
	s.rows[5].Steps = map[string]*Distribution{
		"ci/test": {Counters: Counters{Count: 2, Work: Work{ExecutionUs: 10}}, Durations: []int64{10}},
	}
	s.rows[6].Steps = map[string]*Distribution{
		"ci/test":        {Counters: Counters{Count: 1}, Durations: []int64{0}},
		"ci/deploy/test": {Counters: Counters{Count: 1, Work: Work{ExecutionUs: 4}}, Durations: []int64{4}},
	}
	s.rows[7].Steps = map[string]*Distribution{"unrelated": {Counters: Counters{Count: 1}}}
	got, err := (Service{Store: s}).Revisions(t.Context(), q, "", "")
	if err != nil || len(s.scans) != 1 || s.scans[0] != q {
		t.Fatalf("scan: %+v %v", s.scans, err)
	}
	if len(got.Revisions) != 3 || got.Truncated || got.Revisions[0].Revision != "new" ||
		got.Revisions[0].Count != 3 || got.Revisions[0].LastAt != 16 || got.Revisions[1].Count != 2 {
		t.Fatalf("choices: %+v", got.Revisions)
	}
	a, b := got.Baseline, got.Candidate
	if a == nil || a.Revision != "old" || a.Count != 2 || a.SuccessRate != nil || a.P50Us != 0 ||
		b == nil || b.Revision != "new" || b.FirstAt != 10 || b.LastAt != 16 || b.Latest != "16" ||
		b.LatestStatus != "failed" || b.Count != 3 || b.Canceled != 1 || b.Retries != 2 ||
		a.CacheHits != nil || b.CacheHits == nil || *b.CacheHits != 2 || b.P95QueueUs == nil || *b.P95QueueUs != 0 ||
		b.FirstPassRate == nil || *b.FirstPassRate != 0 ||
		b.SuccessRate == nil || *b.SuccessRate != .5 || b.P50Us != 8 || b.P95Us != 20 {
		t.Fatalf("baseline: %+v candidate: %+v", a, b)
	}
	if got.StepCount != 3 || len(got.Steps) != 3 {
		t.Fatalf("steps: %+v", got.Steps)
	}
	both, removed, added := got.Steps[0], got.Steps[1], got.Steps[2]
	if both.Name != "ci/test" || *both.Baseline.P50Us != 0 || both.Candidate.Count != 5 ||
		both.Candidate.Timed != 4 || *both.Candidate.P50Us != 2 ||
		removed.Name != "ci/deploy/test" || *removed.Baseline.P50Us != 4 || removed.Candidate != nil ||
		added.Name != "ci/new" || added.Baseline != nil || added.Candidate.Count != 1 || added.Candidate.P50Us != nil {
		t.Fatalf("medians: %+v %+v %+v", both, removed, added)
	}
}

func TestRevisionsPinsAndBounds(t *testing.T) {
	s := &projectionStore{}
	// Both requested revisions fall outside the recent list.
	for i := exploreLimit + 3; i >= 1; i-- {
		p := revisionRun(fmt.Sprint(i), int64(i), "passed", 1)
		p.Steps = map[string]*Distribution{fmt.Sprint(i): {Counters: Counters{Count: 1}}}
		s.rows = append(s.rows, p)
	}
	for i := range exploreLimit + 1 {
		s.rows[len(s.rows)-1].Steps[fmt.Sprintf("step-%03d", i)] = &Distribution{
			Counters: Counters{Count: 1, Work: Work{ExecutionUs: 1}},
		}
	}
	s.rows[len(s.rows)-2].Steps["2"].ExecutionUs = 2
	s.rows[len(s.rows)-2].Steps["2"].Durations = []int64{2}
	s.rows = append(s.rows, revisionRun("1", 0, "passed", 3))
	q := Query{Project: "acme", Pipeline: "ci", To: 1000}
	got, err := (Service{Store: s}).Revisions(t.Context(), q, "2", "1")
	if err != nil || !got.Truncated || len(got.Revisions) != exploreLimit+2 ||
		got.Revisions[exploreLimit+1].Count != 2 || got.Candidate.Count != 2 || got.Candidate.P95Us != 3 ||
		got.StepCount != exploreLimit+3 || len(got.Steps) != exploreLimit ||
		got.Steps[0].Name != "2" || got.Steps[1].Name != "step-000" ||
		got.Steps[exploreLimit-1].Name != fmt.Sprintf("step-%03d", exploreLimit-2) {
		t.Fatalf("pinned: %+v %v", got, err)
	}
}

func TestRevisionsSelection(t *testing.T) {
	q := Query{Project: "acme", Pipeline: "ci", To: 3}
	s := &projectionStore{rows: []Projection{revisionRun("b", 2, "passed", 1), revisionRun("a", 1, "failed", 2)}}
	svc := Service{Store: s}
	id := func(c *RevisionCohort) string {
		if c == nil {
			return ""
		}
		return c.Revision
	}
	for _, tc := range []struct {
		from                  int64
		base, candidate, a, b string
	}{
		{0, "b", "a", "b", "a"},
		{0, "b", "", "b", "a"},
		{0, "", "a", "b", "a"},
		{0, "missing", "a", "", "a"},
		{2, "", "", "", "b"},
		{2, "b", "", "b", ""},
	} {
		q.From = tc.from
		got, err := svc.Revisions(t.Context(), q, tc.base, tc.candidate)
		if err != nil || id(got.Baseline) != tc.a || id(got.Candidate) != tc.b || got.Steps == nil {
			t.Errorf("%+v: %+v %v", tc, got, err)
		}
	}
	s.rows = nil
	got, err := svc.Revisions(t.Context(), q, "", "")
	if err != nil || got.Revisions == nil || len(got.Revisions) != 0 || got.Baseline != nil || got.Candidate != nil {
		t.Fatalf("empty: %+v %v", got, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := svc.Revisions(ctx, q, "", ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled: %v", err)
	}
	if _, err := svc.Revisions(t.Context(), Query{From: 1, To: 1}, "", ""); !errors.Is(err, ErrInvalidRange) {
		t.Fatalf("range: %v", err)
	}
}
