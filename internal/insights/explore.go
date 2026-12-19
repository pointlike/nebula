package insights

import (
	"cmp"
	"context"
	"time"

	"nebula/internal/engine"
)

const (
	exploreLimit = 100
	sampleLimit  = 12
)

// Exploration has the Overview wire format, with qualified step rows,
// recent examples and evidence for findings across the entire selection.
type Exploration struct {
	Alerts        []Alert   `json:"alerts"`
	From          int64     `json:"from"`
	To            int64     `json:"to"`
	Totals        Stats     `json:"totals"`
	Previous      *Stats    `json:"previous,omitempty"`
	Series        []Bucket  `json:"series"`
	Pipelines     []Row     `json:"pipelines"`
	PipelineCount int       `json:"pipelineCount"`
	Steps         []Row     `json:"steps"`
	StepCount     int       `json:"stepCount"`
	Recent        []Run     `json:"recent"`
	Findings      []Finding `json:"findings"`
}

type Row struct {
	Project  string      `json:"project"`
	Pipeline string      `json:"pipeline"`
	Name     string      `json:"name,omitempty"`
	Timed    int         `json:"timed"`
	Samples  []RunSample `json:"samples"`
	Stats
}

type RunSample struct {
	ID              string    `json:"id"`
	StartedAt       int64     `json:"startedAt"`
	Status          string    `json:"status"`
	DurationUs      *int64    `json:"durationUs,omitempty"`
	PeakMemoryBytes *int64    `json:"peakMemoryBytes,omitempty"`
	Invocation      engine.ID `json:"invocation,omitempty"`
	Calls           int       `json:"calls,omitempty"`
}

type stepKey struct {
	pipelineKey
	name string
}

type stepGroup struct {
	Distribution
	samples []RunSample
}

type explorer struct {
	window
	steps    map[stepKey]*stepGroup
	findings []Finding
}

// Recent seeks into one chart interval without rebuilding the entire report.
func (s Service) Recent(ctx context.Context, q Query) ([]Run, error) {
	if err := q.validate(); err != nil {
		return nil, err
	}
	q.StepsFrom, q.Limit = q.To, exploreLimit
	recent := []Run{}
	err := s.Store.ScanStats(ctx, q, func(p Projection) { recent = append(recent, p.Run) })
	return recent, err
}

// Explore scans both intervals in one indexed snapshot. The preceding
// interval contributes only to its own totals, never to examples or trends.
func (s Service) Explore(ctx context.Context, q Query, previous bool) (Exploration, error) {
	if err := q.validate(); err != nil {
		return Exploration{}, err
	}
	span := q.To - q.From
	buckets := int64(30)
	if span == (7 * 24 * time.Hour).Microseconds() {
		buckets = 28 // six-hour buckets
	}
	r := explorer{
		window: newWindow(q, buckets, exploreLimit),
		steps:  make(map[stepKey]*stepGroup), findings: []Finding{},
	}
	scan := q
	if previous && q.From >= span {
		scan.From -= span
		scan.StepsFrom = q.From
	}
	var before Distribution
	err := s.Store.ScanStats(ctx, scan, func(p Projection) {
		if p.StartedAt < q.From {
			before.record(p.Status, p.Work, p.DurationUs, true)
			return
		}
		r.add(p)
	})
	if err != nil {
		return Exploration{}, err
	}
	if err := ctx.Err(); err != nil {
		return Exploration{}, err
	}
	report := r.report()
	if scan.From < q.From {
		report.Previous = new(before.stats())
	}
	return report, nil
}

func (r *explorer) add(p Projection) {
	key, pipeline := r.addRun(p.Run)
	if pipeline.evidence == nil {
		pipeline.evidence = &evidence{}
	}
	e := pipeline.evidence
	if len(e.samples) < sampleLimit {
		e.samples = append(e.samples, RunSample{
			ID: p.ID, StartedAt: p.StartedAt, Status: p.Status,
			DurationUs: new(p.DurationUs), PeakMemoryBytes: p.PeakMemoryBytes,
		})
	}
	for name, step := range p.Steps {
		k := stepKey{key, name}
		g := r.steps[k]
		if g == nil {
			g = &stepGroup{}
			r.steps[k] = g
		}
		g.merge(step)
		if len(g.samples) < sampleLimit {
			sample := RunSample{
				ID: p.ID, StartedAt: p.StartedAt, Status: step.status(),
				PeakMemoryBytes: step.PeakMemoryBytes, Calls: step.Count, Invocation: step.Invocation,
			}
			if len(step.Durations) > 0 {
				sample.DurationUs = new(step.ExecutionUs)
			}
			g.samples = append(g.samples, sample)
		}
	}
	r.findings = pipeline.observe(p, r.findings)
}

func (r *explorer) report() Exploration {
	keys, alerts := r.busiest()
	report := Exploration{
		From: r.query.From, To: r.query.To, Totals: r.totals.stats(), Series: r.buckets(),
		Recent: r.recent, Alerts: alerts, Findings: r.findings,
		PipelineCount: len(r.pipelines), Pipelines: make([]Row, 0, len(keys)),
		StepCount: len(r.steps), Steps: make([]Row, 0, min(len(r.steps), exploreLimit)),
	}
	for _, k := range keys {
		g := r.pipelines[k]
		report.Pipelines = append(report.Pipelines, Row{
			Project: k.project, Pipeline: k.pipeline, Stats: g.stats(),
			Timed: len(g.Durations), Samples: g.evidence.samples,
		})
	}
	compare := func(a, b stepKey) int {
		return cmp.Or(cmp.Compare(r.steps[b].ExecutionUs, r.steps[a].ExecutionUs),
			comparePipeline(a.pipelineKey, b.pipelineKey), cmp.Compare(a.name, b.name))
	}
	steps := make([]stepKey, 0, min(len(r.steps), exploreLimit))
	for k := range r.steps {
		steps = retain(steps, k, exploreLimit, compare)
	}
	for _, k := range steps {
		g := r.steps[k]
		report.Steps = append(report.Steps, Row{
			Project: k.project, Pipeline: k.pipeline, Name: k.name, Stats: g.stats(),
			Timed: len(g.Durations), Samples: g.samples,
		})
	}
	return report
}
