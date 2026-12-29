package insights

import (
	"cmp"
	"encoding/json"
	"slices"

	"nebula/internal/engine"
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
	SuccessRate   *float64 `json:"successRate,omitempty"`
	FirstPassRate *float64 `json:"firstPassRate,omitempty"`
	CacheHits     *int     `json:"cacheHits,omitempty"`
	CacheMisses   *int     `json:"cacheMisses,omitempty"`
	RetryTimeUs   *int64   `json:"retryTimeUs,omitempty"`
	P95QueueUs    *int64   `json:"p95QueueUs,omitempty"`
	CriticalRate  *float64 `json:"criticalRate,omitempty"`
	P50Us         int64    `json:"p50Us"`
	P95Us         int64    `json:"p95Us"`
	P99Us         int64    `json:"p99Us"`
}

// Projection is one immutable run. Collapse repeated calls (e.g. wide fan-out)
// but keep their individual measured durations: percentiles cannot be averaged.
type Projection struct {
	Run
	Root         string                   `json:"root,omitempty"` // Child's own root, not its inherited catalog key.
	SingleTurn   bool                     `json:"singleTurn,omitempty"`
	StartDelayUs *int64                   `json:"startDelayUs,omitempty"`
	Steps        map[string]*Distribution `json:"steps,omitempty"`
}

// Decode lets a scan reuse one destination. Clear every reference so
// visitors can retain earlier rows. Run-only reads skip step maps and
// per-call timings for drill-downs and the preceding comparison period.
func (p *Projection) Decode(data []byte, steps bool) error {
	*p = Projection{}
	if !steps {
		return json.Unmarshal(data, &p.Run)
	}
	return json.Unmarshal(data, p)
}

type Distribution struct {
	Counters
	Durations samples     `json:"durations,omitempty"`
	Metrics   stepMetrics `json:"metrics,omitzero"`

	// Prediction metadata only. Repeated calls have no unique start from
	// which to measure wall time through the end of the run.
	CacheHits int       `json:"cacheHits,omitempty"`
	TailUs    int64     `json:"tailUs,omitempty"`
	Placement Placement `json:"placement,omitzero"`

	// Optional in older projections. For repeated calls, link to the worst
	// outcome and separately track the highest measured peak/request ratio.
	Invocation       engine.ID `json:"invocation,omitempty"`
	MemoryPercent    *float64  `json:"memoryPercent,omitempty"`
	MemoryInvocation engine.ID `json:"memoryInvocation,omitempty"`
}

func project(a Analysis) Projection {
	switch a.Status {
	case "passed", "failed", "canceled":
	default:
		return Projection{}
	}
	p := Projection{Run: a.Run, Root: a.childRoot, Steps: make(map[string]*Distribution)}
	p.Metrics = &runMetrics{}
	var firstStart int64
	for _, step := range a.Steps {
		d := group(p.Steps, step.Name)
		status := d.status()
		d.recordQueue(&step)
		d.record(step.Status, step.Work, step.DurationUs, step.Timed)
		if d.Count == 1 {
			d.Placement = step.placement
		} else if d.Placement != step.placement {
			// A repeated label may span workers in the same pool.
			d.Placement.Agent, step.placement.Agent = "", ""
			if d.Placement != step.placement {
				d.Placement = Placement{}
			}
		}
		if step.cacheHit {
			d.CacheHits++
		}
		if step.Status == "passed" && step.Retries != 0 {
			d.Metrics.RetriedPasses++
		}
		for _, m := range []*workMetrics{&d.Metrics.workMetrics, &p.Metrics.workMetrics} {
			m.RetryTimeUs += step.retryTimeUs
			m.UntimedRetry = m.UntimedRetry || step.untimedRetry
		}
		d.TailUs = 0
		if delay := step.startedAt - a.StartedAt; a.Status == "passed" && step.startedAt > 0 && delay >= 0 && delay <= a.DurationUs {
			if firstStart == 0 || step.startedAt < firstStart {
				firstStart = step.startedAt
			}
			if d.Count == 1 && step.Status == "passed" && step.Attempts == 1 && step.DurationUs <= a.DurationUs-delay {
				d.TailUs = a.DurationUs - delay
			}
		}
		if d.status() != status {
			d.Invocation = step.ID
		}
		if step.Attempts > 0 && step.memoryRequest > 0 && step.PeakMemoryBytes != nil {
			percent := 100 * float64(*step.PeakMemoryBytes) / float64(step.memoryRequest)
			if d.MemoryPercent == nil || percent > *d.MemoryPercent {
				d.MemoryPercent, d.MemoryInvocation = new(percent), step.ID
			}
		}
	}
	if firstStart != 0 {
		p.StartDelayUs = new(firstStart - a.StartedAt) // A measured zero is valid.
	}
	return p
}

func (d *Distribution) status() string {
	switch {
	case d.Failed > 0:
		return "failed"
	case d.Canceled > 0:
		return "canceled"
	case d.Blocked > 0:
		return "blocked"
	case d.Passed > 0:
		return "passed"
	}
	return ""
}

func group[K comparable, V any](groups map[K]*V, key K) *V {
	if g := groups[key]; g != nil {
		return g
	}
	g := new(V)
	groups[key] = g
	return g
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
		d.Durations.add(duration)
	}
}

func (d *Distribution) merge(src *Distribution) {
	d.Count += src.Count
	d.Passed += src.Passed
	d.Failed += src.Failed
	d.Canceled += src.Canceled
	d.Blocked += src.Blocked
	d.Work.add(src.Work)
	d.Durations.add(src.Durations...)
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

func comparePipeline(a, b pipelineKey) int {
	return cmp.Or(cmp.Compare(a.project, b.project), cmp.Compare(a.pipeline, b.pipeline))
}

// Keep a small, sorted prefix without materializing every candidate.
func retain[T any](list []T, item T, limit int, compare func(T, T) int) []T {
	if len(list) == limit {
		if compare(item, list[limit-1]) >= 0 {
			return list
		}
		list = list[:limit-1]
	}
	at, _ := slices.BinarySearchFunc(list, item, compare)
	return slices.Insert(list, at, item)
}

type pipelineGroup struct {
	aggregate
	trend
	evidence *evidence
	previous *aggregate
}

// Both reports share the time series, run and pipeline statistics and
// legacy alerts. Their step grouping and drill-down data differ.
type window struct {
	interval
	limit     int
	pipelines map[pipelineKey]*pipelineGroup
	recent    []Run
}

type interval struct {
	query  Query
	width  int64
	totals aggregate
	series []aggregate
}

func newInterval(q Query, buckets int64) interval {
	span := q.To - q.From
	width := 1 + (span-1)/buckets
	return interval{query: q, width: width, series: make([]aggregate, 1+(span-1)/width)}
}

func (r *interval) record(p Run) {
	r.totals.recordRun(p)
	r.series[(p.StartedAt-r.query.From)/r.width].recordRun(p)
}

func newWindow(q Query, buckets int64, limit int) window {
	return window{
		interval:  newInterval(q, buckets),
		pipelines: make(map[pipelineKey]*pipelineGroup), limit: limit, recent: []Run{},
	}
}

// ScanStats supplies only matching runs, newest first.
func (r *window) addRun(p Run) (pipelineKey, *pipelineGroup) {
	r.interval.record(p)
	key := pipelineKey{p.Project, p.Pipeline}
	pipeline := group(r.pipelines, key)
	pipeline.trend.add(p)
	pipeline.recordRun(p)
	if len(r.recent) < r.limit {
		p.Metrics = nil
		r.recent = append(r.recent, p)
	}
	return key, pipeline
}

func (r *interval) buckets() []Bucket {
	series := make([]Bucket, len(r.series))
	for i := range r.series {
		series[i] = Bucket{r.query.From + int64(i)*r.width, r.series[i].stats()}
	}
	return series
}

// Sort durations only for the groups that will actually be displayed.
func (r *window) busiest() ([]pipelineKey, []Alert) {
	compare := func(a, b pipelineKey) int {
		return cmp.Or(cmp.Compare(r.pipelines[b].Count, r.pipelines[a].Count), comparePipeline(a, b))
	}
	keys := make([]pipelineKey, 0, min(len(r.pipelines), r.limit))
	for key := range r.pipelines {
		keys = retain(keys, key, r.limit, compare)
	}
	alerts := []Alert{}
	for _, key := range keys[:min(len(keys), topLimit)] {
		alerts = r.pipelines[key].alerts(key, alerts)
	}
	return keys, alerts
}

type rollup struct {
	window
	steps map[string]*aggregate
}

func newRollup(q Query) *rollup {
	return &rollup{window: newWindow(q, maxBuckets, topLimit), steps: make(map[string]*aggregate)}
}

func (r *rollup) add(p Projection) {
	r.addRun(p.Run)
	for name, step := range p.Steps {
		group(r.steps, name).mergeStep(step, p.Metrics != nil)
	}
}

func (r *rollup) overview() Overview {
	keys, alerts := r.busiest()
	o := Overview{
		Alerts: alerts,
		From:   r.query.From, To: r.query.To, Totals: r.totals.stats(), Recent: r.recent,
		Series: r.buckets(), Pipelines: []PipelineStats{}, Steps: []StepStats{},
	}
	for _, key := range keys {
		o.Pipelines = append(o.Pipelines, PipelineStats{key.project, key.pipeline, r.pipelines[key].stats()})
	}
	compare := func(a, b string) int {
		return cmp.Or(cmp.Compare(r.steps[b].ExecutionUs, r.steps[a].ExecutionUs), cmp.Compare(a, b))
	}
	names := make([]string, 0, min(len(r.steps), topLimit))
	for name := range r.steps {
		names = retain(names, name, topLimit, compare)
	}
	for _, name := range names {
		o.Steps = append(o.Steps, StepStats{name, r.steps[name].stats()})
	}
	return o
}
