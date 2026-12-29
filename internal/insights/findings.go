package insights

import (
	"cmp"
	"math"
	"slices"

	"nebula/internal/engine"
)

type Finding struct {
	Kind     string       `json:"kind"`
	Project  string       `json:"project"`
	Pipeline string       `json:"pipeline"`
	Name     string       `json:"name,omitempty"`
	Recent   Cohort       `json:"recent"`
	Previous *Cohort      `json:"previous,omitempty"`
	Changes  []StepChange `json:"changes"`
}

type Cohort struct {
	Value   float64         `json:"value"`
	Example string          `json:"example"`
	Samples []FindingSample `json:"samples"`
}

type FindingSample struct {
	ID        string  `json:"id"`
	StartedAt int64   `json:"startedAt"`
	Status    string  `json:"status"`
	Value     float64 `json:"value"`
}

type StepChange struct {
	Name       string    `json:"name"`
	Before     float64   `json:"before"`
	Now        float64   `json:"now"`
	ID         string    `json:"id"`
	Invocation engine.ID `json:"invocation,omitempty"`
}

const (
	findingLimit = 20
	changeLimit  = 4
)

var findingPriority = map[string]int{"duration": 0, "failures": 1, "retries": 2, "queue": 3, "memory": 4, "improvement": 5}

func (f Finding) delta() float64 {
	if f.Previous == nil {
		return f.Recent.Value
	}
	return math.Abs(f.Recent.Value - f.Previous.Value)
}

func compareFinding(a, b Finding) int {
	return cmp.Or(cmp.Compare(findingPriority[a.Kind], findingPriority[b.Kind]), cmp.Compare(b.delta(), a.delta()),
		cmp.Compare(a.Project, b.Project), cmp.Compare(a.Pipeline, b.Pipeline), cmp.Compare(a.Name, b.Name))
}

func compareChange(a, b StepChange) int {
	return cmp.Or(cmp.Compare(math.Abs(b.Now-b.Before), math.Abs(a.Now-a.Before)), cmp.Compare(a.Name, b.Name))
}

// Each pipeline needs two independent windows. Keep only the measurements
// needed for comparison, never a Projection or its per-call duration arrays.
// Discard the temporary step data as soon as each window is complete.
type evidence struct {
	samples   []RunSample
	decisions Cohort
	failures  map[string]StepChange
	passed    []success
	steps     map[string][]reading
}

type success struct {
	id         string
	startedAt  int64
	durationUs int64
	queueUs    int64
	retries    int
}

type reading struct {
	invocation       engine.ID
	executionUs      int64
	queueUs          int64
	retries          int
	memoryPercent    *float64
	memoryInvocation engine.ID
}

func (g *pipelineGroup) observe(p Projection, list []Finding) []Finding {
	if p.Status != "passed" && p.Status != "failed" {
		return list
	}
	e := g.evidence
	if decided := g.Passed + g.Failed; decided <= 10 {
		e.decision(p)
		if decided == 10 {
			if g.Failed >= 2 {
				f := Finding{Kind: "failures", Project: p.Project, Pipeline: p.Pipeline,
					Recent: e.decisions, Changes: []StepChange{}}
				for _, c := range e.failures {
					f.Changes = retain(f.Changes, c, changeLimit, compareChange)
				}
				list = retain(list, f, findingLimit, compareFinding)
			}
			e.decisions, e.failures = Cohort{}, nil
		}
	}
	if p.Status == "passed" && g.Passed <= 10 {
		e.success(p)
		if g.Passed == 10 {
			list = e.compare(p.Identity, list)
			e.passed, e.steps = nil, nil
		}
	}
	return list
}

func (e *evidence) decision(p Projection) {
	s := FindingSample{ID: p.ID, StartedAt: p.StartedAt, Status: p.Status}
	if p.Status == "failed" {
		s.Value = 1
		e.decisions.Value++
		if e.decisions.Example == "" {
			e.decisions.Example = p.ID
		}
	}
	e.decisions.Samples = append(e.decisions.Samples, s)
	for name, d := range p.Steps {
		if d.Failed == 0 {
			continue
		}
		if e.failures == nil {
			e.failures = make(map[string]StepChange)
		}
		c := e.failures[name]
		if c.Now == 0 || p.ID == e.decisions.Example {
			c.Name, c.ID, c.Invocation = name, p.ID, d.Invocation
		}
		c.Now++ // Count affected runs, not failed calls.
		e.failures[name] = c
	}
}

func (e *evidence) success(p Projection) {
	if len(e.passed) == 0 {
		e.steps = make(map[string][]reading, len(p.Steps))
	}
	for name, d := range p.Steps {
		series := e.steps[name]
		// A step missing from any of the ten successes cannot be compared.
		if len(series) != len(e.passed) {
			continue
		}
		execution := d.ExecutionUs
		if len(d.Durations) == 0 {
			if d.Passed == 0 && d.Retries == 0 && d.QueueUs == 0 && d.MemoryPercent == nil {
				continue
			}
			execution = -1 // No measured execution time; zero is a measurement.
		}
		e.steps[name] = append(series, reading{
			invocation: d.Invocation, executionUs: execution, queueUs: d.QueueUs, retries: d.Retries,
			memoryPercent: d.MemoryPercent, memoryInvocation: d.MemoryInvocation,
		})
	}
	e.passed = append(e.passed, success{p.ID, p.StartedAt, p.DurationUs, p.QueueUs, p.Retries})
}

// The representative is the newest actual median observation, or the
// newest maximum contributor for a sum. Never reorder the evidence.
func summarizeFive(kind string, values []float64) (float64, int) {
	if kind == "retries" {
		var total float64
		var highest int
		for i, v := range values {
			total += v
			if v > values[highest] {
				highest = i
			}
		}
		return total, highest
	}
	var sorted [5]float64
	copy(sorted[:], values)
	slices.Sort(sorted[:])
	return sorted[2], slices.Index(values, sorted[2])
}

func (e *evidence) cohort(offset int, values []float64, value float64, example int) Cohort {
	c := Cohort{Value: value, Example: e.passed[offset+example].id, Samples: make([]FindingSample, 5)}
	for i, v := range values {
		p := &e.passed[offset+i]
		c.Samples[i] = FindingSample{ID: p.id, StartedAt: p.startedAt, Status: "passed", Value: v}
	}
	return c
}

func (e *evidence) compare(id Identity, list []Finding) []Finding {
	// All memory findings compare the same ten successes. Rank their
	// changes once, then link each change to that finding's own example.
	var memory []StepChange
	compare := func(kind, name string, values [10]float64) {
		now, recent := summarizeFive(kind, values[:5])
		before, previous := summarizeFive(kind, values[5:])
		switch kind {
		case "duration":
			if before-now >= 100_000 && 10*now <= 7*before {
				kind = "improvement"
			} else if !regression(e.passed[recent].durationUs, e.passed[5+previous].durationUs) {
				return
			}
		case "retries":
			// A single noisy run cannot trigger a retry finding.
			if now-before < 2 || now < 1.5*before || now == values[recent] {
				return
			}
		case "queue":
			if now-before < 5_000_000 || now < 1.5*before {
				return
			}
		case "memory":
			if now < 90 || now-before < 10 {
				return
			}
		}
		f := Finding{Kind: kind, Name: name, Project: id.Project, Pipeline: id.Pipeline,
			Recent: Cohort{Value: now}, Previous: &Cohort{Value: before}}
		if len(list) == findingLimit && compareFinding(f, list[findingLimit-1]) >= 0 {
			return // Don't build evidence below the cutoff.
		}
		f.Recent = e.cohort(0, values[:5], now, recent)
		*f.Previous = e.cohort(5, values[5:], before, previous)
		if kind == "memory" {
			if memory == nil {
				memory = e.changes(kind)
			}
			f.Changes = slices.Clone(memory)
		} else {
			f.Changes = e.changes(kind)
		}
		for i := range f.Changes {
			c := &f.Changes[i]
			d := e.steps[c.Name][recent]
			c.ID, c.Invocation = f.Recent.Example, d.invocation
			if kind == "memory" && d.memoryInvocation != 0 {
				c.Invocation = d.memoryInvocation
			}
		}
		list = retain(list, f, findingLimit, compareFinding)
	}

	var durations, retries, queues [10]float64
	for i, p := range e.passed {
		durations[i], retries[i], queues[i] = float64(p.durationUs), float64(p.retries), float64(p.queueUs)
	}
	compare("duration", "", durations)
	compare("retries", "", retries)
	compare("queue", "", queues)
	for name, series := range e.steps {
		if values, ok := stepValues("memory", series); ok {
			compare("memory", name, values)
		}
	}

	return list
}

func stepValues(kind string, series []reading) (values [10]float64, ok bool) {
	if len(series) != len(values) {
		return values, false
	}
	for i, s := range series {
		switch kind {
		case "duration", "improvement":
			if s.executionUs < 0 {
				return values, false
			}
			values[i] = float64(s.executionUs)
		case "queue":
			values[i] = float64(s.queueUs)
		case "retries":
			values[i] = float64(s.retries)
		case "memory":
			if s.memoryPercent == nil {
				return values, false
			}
			values[i] = *s.memoryPercent
		}
	}
	return values, true
}

func (e *evidence) changes(kind string) []StepChange {
	changes := []StepChange{}
	for name, series := range e.steps {
		values, ok := stepValues(kind, series)
		if !ok {
			continue
		}
		now, _ := summarizeFive(kind, values[:5])
		before, _ := summarizeFive(kind, values[5:])
		if now != before {
			c := StepChange{Name: name, Before: before, Now: now}
			changes = retain(changes, c, changeLimit, compareChange)
		}
	}
	return changes
}
