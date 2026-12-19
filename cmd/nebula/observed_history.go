package main

import (
	"context"
	"errors"
	"time"

	"nebula/internal/engine"
	"nebula/internal/telemetry/export/otlp"
)

// Only new, successful appends can publish facts. A recovered prefix restores
// timing context, but never increments execution or application counters.
type observedHistory struct {
	engine.History
	o         *observation
	start     int64
	replaying time.Time
	segment   otlp.Span
	pending   map[engine.ID]attemptClock
}

type attemptClock struct {
	queued int64
	agent  string
}

// start is established by Load or the Started commit before any workers
// exist. Only read immutable identity here: handlers run concurrently.
func (h *observedHistory) traceParent(ctx context.Context) string {
	run, id, attempt := engine.ObservedAttempt(ctx)
	if id == 0 {
		return ""
	}
	return otlp.AttemptParent(run, h.start, int(id), attempt)
}

func (h *observedHistory) Load(ctx context.Context, id string) ([]engine.Event, error) {
	h.replaying = time.Now()
	events, err := h.History.Load(ctx, id)
	if err == nil && len(events) > 0 {
		h.start = events[0].At
		h.o.ReplayedEvents.Add(uint64(len(events)))
		// At suspension there are no outstanding attempts. For interrupted
		// work only the suffix since the last sleep could contain any.
		for i := len(events) - 1; i >= 0; i-- {
			if events[i].Kind == engine.Waiting || i == 0 {
				for _, e := range events[i:] {
					h.track(e)
					for _, r := range e.Results {
						delete(h.pending, r.Invocation)
					}
				}
				break
			}
		}
	}
	return events, err
}

func (h *observedHistory) track(e engine.Event) {
	if len(e.Attempts) > 0 && h.pending == nil {
		h.pending = make(map[engine.ID]attemptClock, len(e.Attempts))
	}
	for _, a := range e.Attempts {
		h.pending[a.Invocation] = attemptClock{queued: e.At}
	}
	if h.o.traces != nil {
		for _, a := range e.Authorizations {
			if t, ok := h.pending[a.Invocation]; ok {
				t.agent = a.Agent
				h.pending[a.Invocation] = t
			}
		}
	}
}

// Replay ends at the first new decision, or on return if the prefix was
// terminal or recovery stopped before writing anything.
func (h *observedHistory) finishReplay(end time.Time, err error) {
	// Reconciliation can commit verified siblings before refusing a
	// missing outcome. Count the refusal even if that ended replay timing.
	if errors.Is(err, engine.ErrIndeterminate) {
		h.o.RecoveryRefusals.Add(1)
	}
	if !h.replaying.IsZero() {
		h.o.ReplayTime.Observe(end.Sub(h.replaying))
		h.replaying = time.Time{}
	}
}

func (h *observedHistory) Append(ctx context.Context, id string, version int, e engine.Event) error {
	o := h.o
	start := time.Now()
	h.finishReplay(start, nil)
	err := h.History.Append(ctx, id, version, e)
	o.Storage.AppendDuration.Observe(time.Since(start))
	if err != nil {
		if !errors.Is(err, engine.ErrSignalChanged) {
			o.Storage.AppendErrors.Add(1)
		}
		return err
	}
	if e.Kind == engine.Started {
		o.Runs.Started.Add(1)
		h.start = e.At
		o.Storage.CheckpointBytes.Add(uint64(len(e.ResumeData)))
	}
	if e.Kind == engine.Ready || e.Kind == engine.Dispatched {
		var bytes uint64
		for _, a := range e.StepCommands() {
			bytes += uint64(len(a.Input))
		}
		if bytes != 0 {
			o.Storage.CheckpointBytes.Add(bytes)
		}
	}
	if o.traces != nil && h.segment.Start == 0 {
		h.segment.Run, h.segment.RunStart = id, h.start
		h.segment.Start, h.segment.Segment = e.At, version+1
	}
	h.track(e)
	if len(e.Signals) > 0 {
		o.Signals.Registered.Add(uint64(len(e.Signals)))
	}
	if e.Kind == engine.Signaled && e.Signal != nil {
		if e.Signal.ReceivedAt == 0 {
			o.Signals.TimedOut.Add(1)
		} else {
			o.Signals.Received.Add(1)
			o.Storage.CheckpointBytes.Add(uint64(len(e.Signal.Data)))
		}
	}
	if o.app != nil {
		for _, m := range e.Observations {
			if m.Kind != "log" && !o.app.Record(m.Kind, m.Name, m.Value, m.Labels) {
				o.Dropped.Add(1)
			}
		}
	}
	for _, r := range e.Results {
		t := h.pending[r.Invocation]
		delete(h.pending, r.Invocation)
		h.result(r, t, e.At)
	}
	if e.Failure != "" && e.Kind != engine.Canceled {
		o.Storage.CheckpointBytes.Add(uint64(len(e.Failure)))
	}
	switch e.Kind {
	case engine.Waiting:
		h.segment.Status = engine.Waiting
	case engine.Canceled:
		h.segment.Status = engine.Canceled
		o.Runs.Canceled.Add(1)
	case engine.Finished:
		if e.Failure == "" {
			h.segment.Status = "passed"
			o.Runs.Passed.Add(1)
		} else {
			h.segment.Status = "failed"
			o.Runs.Failed.Add(1)
		}
	default:
		return nil
	}
	if e.Kind != engine.Waiting && h.start > 0 {
		o.Runs.Duration.Observe(elapsed(h.start, e.At))
		o.completedRun(id)
	}
	if o.traces != nil {
		h.segment.End = e.At
		o.traces.Record(h.segment)
	}
	return nil
}

func elapsed(from, to int64) time.Duration {
	return time.Duration(max(0, to-from)) * time.Microsecond
}

// Cancellation outside an active VM still terminates the logical run. Only
// the cancellation instant belongs to this segment, not the preceding sleep.
func (o *observation) canceledRun(id string, started, ended int64, seq int) {
	o.Runs.Canceled.Add(1)
	o.completedRun(id)
	if started > 0 {
		o.Runs.Duration.Observe(elapsed(started, ended))
	}
	if o.traces != nil {
		o.traces.Record(otlp.Span{Run: id, RunStart: started, Segment: seq,
			Start: ended, End: ended, Status: engine.Canceled})
	}
}

func (h *observedHistory) result(r engine.Result, t attemptClock, at int64) {
	o := h.o
	s := &o.Steps
	o.Storage.CheckpointBytes.Add(uint64(len(r.Output) + len(r.Error)))
	if r.Attempt == 0 {
		// Inherited results and unstarted queue cancellations have no
		// physical attempt, worker timings or executor span.
		return
	}
	s.Attempts.Add(1)
	if r.Cache != nil && r.Cache.Status == "hit" {
		s.CacheHits.Add(1)
	}
	status := "passed"
	if r.Error != "" {
		status = "failed"
		if r.Failure != nil {
			switch r.Failure.Kind {
			case "indeterminate", "interrupted":
				status = "indeterminate"
				s.Indeterminate.Add(1)
			case "preempted":
				status = "preempted"
				s.Preemptions.Add(1)
			case "canceled", "timeout":
				status = "canceled"
			}
		}
	}
	if status == "failed" || status == "indeterminate" {
		s.Failed.Add(1)
	}
	if r.RetryAt != 0 {
		if status == "indeterminate" {
			s.Recoveries.Add(1)
		} else if status != "preempted" {
			s.Retries.Add(1)
		}
	} else if r.Error == "" {
		s.PassedLogical.Add(1)
	} else if status == "failed" || status == "indeterminate" {
		s.FailedLogical.Add(1)
	}
	begin, end := at, at
	if r.Timing != nil {
		begin, end = r.Timing.StartedAt, r.Timing.EndedAt
		s.Duration.Observe(elapsed(begin, end))
		if t.queued > 0 {
			s.QueueTime.Observe(elapsed(t.queued, begin))
		}
	}
	if o.traces != nil {
		span := h.segment
		span.Invocation, span.Attempt, span.Agent = int(r.Invocation), r.Attempt, t.agent
		span.Start, span.End, span.Status = begin, end, status
		o.traces.Record(span)
	}
}
