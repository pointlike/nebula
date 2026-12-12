package simulation

import (
	"cmp"
	"errors"
	"math"
	"slices"
	"time"
)

func rank[T int | int64](sorted []T, p int) T {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[(len(sorted)*p-1)/100]
}

type pipelineResults struct {
	PipelineStats
	elapsed []int64
}

// Match insights: the longest execution-weighted dependency chain. Neither
// queueing, retry delays nor waits contribute worker time. The lower
// invocation number breaks ties independently of completion order.
type chain struct {
	total          int64
	tail, previous int
}

func (a chain) longer(b chain) chain {
	if b.total > a.total || b.total == a.total && b.tail < a.tail {
		return b
	}
	return a
}

func (s *simulator) completeRun(r *simRun) {
	s.record("finished", r, 0, "", r.terminal)
	us := s.now - r.AtUs
	s.elapsed = append(s.elapsed, us)
	r.pipeline.elapsed = append(r.pipeline.elapsed, us)
	s.result.Completed++
	r.pipeline.Completed++
	switch r.terminal {
	case "passed":
		s.result.Passed++
	case "indeterminate":
		s.result.Indeterminate++
	default:
		s.result.Failed++
		r.pipeline.Failed++
	}
	for i := r.best.tail; i != 0; {
		n := &r.nodes[i-1]
		n.stats.CriticalUs += n.execution
		i = n.path.previous
	}
}

func (s *simulator) record(kind string, r *simRun, id int, agent, detail string) {
	if s.opt.TraceLimit == 0 {
		return
	}
	if len(s.result.Trace) == s.opt.TraceLimit {
		s.result.Truncated = true
		return
	}
	e := Event{AtUs: s.now, Type: kind, Invocation: id, Agent: agent, Detail: detail, Running: s.running, Queued: s.queued}
	if r != nil {
		e.Run, e.Pipeline = r.number, r.Pipeline
		if id != 0 {
			e.Step = r.nodes[id-1].Name
		}
	}
	s.result.Trace = append(s.result.Trace, e)
}

func (s *simulator) point(at int64) {
	s.result.Series = append(s.result.Series, Point{AtUs: at, Running: s.running, Queued: s.queued, Completed: s.result.Completed})
}

// Integrate the final scheduler partition over each open interval. This is
// independent of trace retention and never asks for individual ticket details.
func (s *simulator) advance(at int64) error {
	if at == s.now {
		return nil
	}
	width := 1 + (s.w.DurationUs-1)/120
	for t := int64(len(s.result.Series)) * width; t < at; t += width {
		s.point(t)
	}
	delta := at - s.now
	s.now = at
	if int64(s.queued) > (math.MaxInt64-s.result.QueueUs)/delta || int64(s.running) > (math.MaxInt64-s.executionUs)/delta {
		return errors.New("aggregate simulation time overflows microseconds")
	}
	s.executionUs += delta * int64(s.running)
	if s.queued == 0 {
		return nil
	}
	s.result.QueueUs += delta * int64(s.queued)
	add := func(reason string, n int) {
		if n > 0 {
			s.result.Waiting[reason] += delta * int64(n)
		}
	}
	if s.down {
		add("service outage", s.queued)
		return nil
	}
	b := s.blocked
	add("no matching agent", b.NoAgent)
	add("capacity", b.Capacity)
	add("queue paused", b.QueuePaused)
	add("queue run limit", b.QueueLimit)
	add("run parallelism limit", b.RunLimit)
	add("concurrency group limit", b.Concurrency)
	return nil
}

func (s *simulator) report() (Result, error) {
	m := &s.result
	m.Unfinished = m.Arrivals - m.Completed
	m.Backlog = s.queued
	if s.queued != 0 {
		m.Blocked = s.driver.Unplaceable()
	}
	s.point(s.now)
	m.GrowingQueue = growingQueue(m.Series, s.w.DurationUs)
	for _, r := range s.live {
		if err := s.ctx.Err(); err != nil {
			return Result{}, err
		}
		for i := range r.nodes {
			n := &r.nodes[i]
			if n.queued {
				n.stats.QueueUs += s.now - n.queuedAt
			}
		}
	}
	for _, a := range s.roster {
		a.integrate(s.now)
		for _, c := range a.active {
			s.account(c)
		}
		if a.capacity > 0 {
			a.stats.Utilization = min(1, float64(a.stats.BusyUs)/a.capacity)
		}
		m.Agents = append(m.Agents, a.stats)
	}
	for _, st := range s.steps {
		m.Steps = append(m.Steps, *st)
	}
	for _, p := range s.pipelines {
		slices.Sort(p.elapsed)
		p.P95Us = rank(p.elapsed, 95)
		m.Pipelines = append(m.Pipelines, p.PipelineStats)
	}
	slices.SortFunc(m.Agents, func(a, b AgentStats) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(m.Steps, func(a, b StepStats) int { return cmp.Compare(a.Name, b.Name) })
	slices.SortFunc(m.Pipelines, func(a, b PipelineStats) int { return cmp.Compare(a.Pipeline, b.Pipeline) })
	slices.Sort(s.elapsed)
	m.P50Us, m.P95Us, m.P99Us = rank(s.elapsed, 50), rank(s.elapsed, 95), rank(s.elapsed, 99)
	m.Throughput = float64(m.Completed) * float64(time.Hour/time.Microsecond) / float64(s.w.DurationUs)
	if slices.ContainsFunc(s.opt.Faults, func(f Fault) bool { return f.Type != "burst" }) {
		m.Warnings = append(m.Warnings, "Attempt faults are sampled at grant. Storage targets use measured transfer time. Disconnects allow 15s of execution and 30s for receipt reconciliation; crashes lose active commands.")
	}
	if err := s.ctx.Err(); err != nil {
		return Result{}, err
	}
	return *m, nil
}
