package insights

import (
	"cmp"
	"slices"
)

const (
	maxBuckets = 60
	topLimit   = 20
)

type Overview struct {
	Alerts    []Alert         `json:"alerts"`
	From      int64           `json:"from"`
	To        int64           `json:"to"`
	Totals    Stats           `json:"totals"`
	Series    []Bucket        `json:"series"`
	Pipelines []PipelineStats `json:"pipelines"`
	Steps     []StepStats     `json:"steps"`
	Recent    []Run           `json:"recent"`
}

type Bucket struct {
	At int64 `json:"at"`
	Stats
}

type PipelineStats struct {
	Project  string `json:"project"`
	Pipeline string `json:"pipeline"`
	Stats
}

type StepStats struct {
	Name string `json:"name"`
	Stats
}

type Counters struct {
	Count    int `json:"count"`
	Passed   int `json:"passed"`
	Failed   int `json:"failed"`
	Canceled int `json:"canceled"`
	Blocked  int `json:"blocked,omitempty"`
	Work
}

type Stats struct {
	Counters
	SuccessRate *float64 `json:"successRate,omitempty"`
	P50Us       int64    `json:"p50Us"`
	P95Us       int64    `json:"p95Us"`
	P99Us       int64    `json:"p99Us"`
}

// Projection is one immutable run. Collapse repeated calls (e.g. wide fan-out)
// but keep their individual measured durations: percentiles cannot be averaged.
type Projection struct {
	Run
	Steps map[string]*Distribution `json:"steps,omitempty"`
}

type Distribution struct {
	Counters
	Durations []int64 `json:"durations,omitempty"`
}

func project(a Analysis) Projection {
	switch a.Status {
	case "passed", "failed", "canceled":
	default:
		return Projection{}
	}
	p := Projection{Run: a.Run, Steps: make(map[string]*Distribution)}
	for _, step := range a.Steps {
		group(p.Steps, step.Name).record(step.Status, step.Work, step.DurationUs, step.timed)
	}
	return p
}

func group[K comparable](groups map[K]*Distribution, key K) *Distribution {
	if groups[key] == nil {
		groups[key] = &Distribution{}
	}
	return groups[key]
}

func (d *Distribution) record(status string, work Work, duration int64, timed bool) {
	d.Count++
	switch status {
	case "passed":
		d.Passed++
	case "failed":
		d.Failed++
	case "canceled":
		d.Canceled++
	case "blocked":
		d.Blocked++
	}
	d.Work.add(work)
	if timed {
		d.Durations = append(d.Durations, duration)
	}
}

func (d *Distribution) merge(src *Distribution) {
	d.Count += src.Count
	d.Passed += src.Passed
	d.Failed += src.Failed
	d.Canceled += src.Canceled
	d.Blocked += src.Blocked
	d.Work.add(src.Work)
	d.Durations = append(d.Durations, src.Durations...)
}

func (d *Distribution) stats() Stats {
	s := Stats{Counters: d.Counters}
	// A cancellation or a blocked consumer is not a failed execution.
	if decided := d.Passed + d.Failed; decided != 0 {
		rate := float64(d.Passed) / float64(decided)
		s.SuccessRate = &rate
	}
	if n := len(d.Durations); n != 0 {
		slices.Sort(d.Durations)
		// Nearest rank: ceil(p*n/100), one-based. Zero is a valid sample.
		at := func(p int) int64 { return d.Durations[(p*n-1)/100] }
		s.P50Us, s.P95Us, s.P99Us = at(50), at(95), at(99)
	}
	return s
}

type pipelineKey struct{ project, pipeline string }

type rollup struct {
	query     Query
	width     int64
	totals    Distribution
	series    []Distribution
	pipelines map[pipelineKey]*Distribution
	trends    map[pipelineKey]*trend
	steps     map[string]*Distribution
	recent    []Run
}

func newRollup(q Query) *rollup {
	span := q.To - q.From
	width := 1 + (span-1)/maxBuckets
	return &rollup{
		query: q, width: width, series: make([]Distribution, 1+(span-1)/width),
		pipelines: make(map[pipelineKey]*Distribution), trends: make(map[pipelineKey]*trend),
		steps: make(map[string]*Distribution), recent: []Run{},
	}
}

// ScanStats supplies only matching runs, newest first.
func (r *rollup) add(p Projection) {
	if len(r.recent) < topLimit {
		r.recent = append(r.recent, p.Run)
	}
	bucket := &r.series[(p.StartedAt-r.query.From)/r.width]
	key := pipelineKey{p.Project, p.Pipeline}
	pipeline := group(r.pipelines, key)
	if r.trends[key] == nil {
		r.trends[key] = &trend{}
	}
	r.trends[key].add(p.Run)
	for _, d := range []*Distribution{&r.totals, bucket, pipeline} {
		d.record(p.Status, p.Work, p.DurationUs, p.StartedAt != 0)
	}
	for name, step := range p.Steps {
		group(r.steps, name).merge(step)
	}
}

func (r *rollup) overview() Overview {
	o := Overview{
		Alerts: []Alert{},
		From:   r.query.From, To: r.query.To, Totals: r.totals.stats(), Recent: r.recent,
		Series: make([]Bucket, len(r.series)), Pipelines: []PipelineStats{}, Steps: []StepStats{},
	}
	for i := range r.series {
		o.Series[i] = Bucket{r.query.From + int64(i)*r.width, r.series[i].stats()}
	}
	// Most active pipelines and most expensive steps first. Sort durations
	// only for the groups that will actually be displayed.
	keys := make([]pipelineKey, 0, len(r.pipelines))
	for key := range r.pipelines {
		keys = append(keys, key)
	}
	slices.SortFunc(keys, func(a, b pipelineKey) int {
		return cmp.Or(cmp.Compare(r.pipelines[b].Count, r.pipelines[a].Count),
			cmp.Compare(a.project, b.project), cmp.Compare(a.pipeline, b.pipeline))
	})
	for _, key := range keys[:min(len(keys), topLimit)] {
		o.Pipelines = append(o.Pipelines, PipelineStats{key.project, key.pipeline, r.pipelines[key].stats()})
		o.Alerts = r.trends[key].alerts(key, o.Alerts)
	}
	names := make([]string, 0, len(r.steps))
	for name := range r.steps {
		names = append(names, name)
	}
	slices.SortFunc(names, func(a, b string) int {
		return cmp.Or(cmp.Compare(r.steps[b].ExecutionUs, r.steps[a].ExecutionUs), cmp.Compare(a, b))
	})
	for _, name := range names[:min(len(names), topLimit)] {
		o.Steps = append(o.Steps, StepStats{name, r.steps[name].stats()})
	}
	return o
}
