package insights

import (
	"cmp"
	"context"
	"errors"
)

var ErrRevisionSelection = errors.New("expected a project, pipeline and distinct revisions")

type RevisionComparison struct {
	Revisions []*RevisionChoice `json:"revisions"`
	Truncated bool              `json:"truncated,omitempty"`
	Baseline  *RevisionCohort   `json:"baseline,omitempty"`
	Candidate *RevisionCohort   `json:"candidate,omitempty"`
	StepCount int               `json:"stepCount"`
	Steps     []RevisionStep    `json:"steps"`
}

type RevisionChoice struct {
	Revision string `json:"revision"`
	LastAt   int64  `json:"lastAt"`
	Count    int    `json:"count"`
}

type RevisionCohort struct {
	Revision     string `json:"revision"`
	FirstAt      int64  `json:"firstAt"`
	LastAt       int64  `json:"lastAt"`
	Latest       string `json:"latest"`
	LatestStatus string `json:"latestStatus"`
	Stats
}

type RevisionStep struct {
	Name      string          `json:"name"`
	Baseline  *RevisionMedian `json:"baseline,omitempty"`
	Candidate *RevisionMedian `json:"candidate,omitempty"`
}

// An absent step, a step without timed calls and a measured zero differ.
type RevisionMedian struct {
	Count int    `json:"count"`
	Timed int    `json:"timed"`
	P50Us *int64 `json:"p50Us,omitempty"`
}

type revisionGroup struct {
	aggregate
	latest  Run
	firstAt int64
}

func (g *revisionGroup) add(r Run) {
	if g.Count == 0 {
		g.latest = r
	}
	g.firstAt = r.StartedAt
	g.recordRun(r)
}

func (g *revisionGroup) cohort() *RevisionCohort {
	if g.Count == 0 {
		return nil
	}
	return &RevisionCohort{
		Revision: g.latest.Revision, FirstAt: g.firstAt, LastAt: g.latest.StartedAt,
		Latest: g.latest.ID, LatestStatus: g.latest.Status, Stats: g.stats(),
	}
}

type revisionStepGroup struct {
	name                string
	baseline, candidate Distribution
}

func compareRevisionWork(a, b *revisionStepGroup) int {
	return cmp.Or(
		cmp.Compare(b.baseline.ExecutionUs+b.candidate.ExecutionUs, a.baseline.ExecutionUs+a.candidate.ExecutionUs),
		cmp.Compare(b.baseline.Count+b.candidate.Count, a.baseline.Count+a.candidate.Count),
		cmp.Compare(a.name, b.name),
	)
}

func revisionMedian(d *Distribution) *RevisionMedian {
	if d.Count == 0 {
		return nil
	}
	m := &RevisionMedian{Count: d.Count, Timed: len(d.Durations)}
	if m.Timed != 0 {
		m.P50Us = new(d.stats().P50Us)
	}
	return m
}

// Revisions scans newest first, so the first two distinct recorded revisions
// can be selected before any of their samples pass the cursor. Explicit IDs
// remain pinned even outside the list of recent choices or the time window.
func (s Service) Revisions(ctx context.Context, q Query, base, candidate string) (RevisionComparison, error) {
	if err := q.validate(); err != nil {
		return RevisionComparison{}, err
	}
	if q.Project == "" || q.Pipeline == "" || base != "" && base == candidate {
		return RevisionComparison{}, ErrRevisionSelection
	}
	report := RevisionComparison{Revisions: []*RevisionChoice{}, Steps: []RevisionStep{}}
	choices := make(map[string]*RevisionChoice)
	var a, b revisionGroup
	steps := make(map[string]*revisionStepGroup)
	scan := Query{From: q.From, To: q.To, Project: q.Project, Pipeline: q.Pipeline}
	err := s.Store.ScanStats(ctx, scan, func(p Projection) {
		id := p.Revision
		if id == "" {
			return
		}
		if candidate == "" && id != base {
			candidate = id
		}
		if base == "" && id != candidate {
			base = id
		}
		choice := choices[id]
		if choice == nil {
			if len(choices) >= exploreLimit && id != base && id != candidate {
				report.Truncated = true
				return
			}
			choice = &RevisionChoice{Revision: id, LastAt: p.StartedAt}
			choices[id] = choice
			report.Revisions = append(report.Revisions, choice)
		}
		choice.Count++
		switch id {
		case base:
			a.add(p.Run)
		case candidate:
			b.add(p.Run)
		default:
			return
		}
		for name, d := range p.Steps {
			g := steps[name]
			if g == nil {
				g = &revisionStepGroup{name: name}
				steps[name] = g
			}
			if id == base {
				g.baseline.merge(d)
			} else {
				g.candidate.merge(d)
			}
		}
	})
	if err != nil {
		return RevisionComparison{}, err
	}
	if err := ctx.Err(); err != nil {
		return RevisionComparison{}, err
	}
	report.Baseline, report.Candidate = a.cohort(), b.cohort()
	if report.Baseline == nil || report.Candidate == nil {
		return report, nil
	}

	// Rank the union before sorting samples. A step can occur on just one side.
	report.StepCount = len(steps)
	top := make([]*revisionStepGroup, 0, min(len(steps), exploreLimit))
	for _, g := range steps {
		if err := ctx.Err(); err != nil {
			return RevisionComparison{}, err
		}
		top = retain(top, g, exploreLimit, compareRevisionWork)
	}
	for _, g := range top {
		if err := ctx.Err(); err != nil {
			return RevisionComparison{}, err
		}
		report.Steps = append(report.Steps, RevisionStep{
			Name: g.name, Baseline: revisionMedian(&g.baseline), Candidate: revisionMedian(&g.candidate),
		})
	}
	return report, nil
}
