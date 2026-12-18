package runs

import (
	"cmp"
	"context"
	"errors"

	"nebula/internal/engine"
	"nebula/internal/scheduler"
)

// Execution describes the current work, not the journal lifecycle. It is
// comparable so an unchanged sample never generates an SSE update.
type Execution struct {
	Phase      string `json:"phase,omitempty"`
	Reason     string `json:"reason,omitempty"`
	Executing  int    `json:"executing,omitempty"`
	Queued     int    `json:"queued,omitempty"`
	PhaseSince int64  `json:"phaseSince,omitempty"`
}

// Project gives executing siblings precedence over placement blockers.
func Project(a scheduler.Activity) Execution {
	e := Execution{Executing: a.Executing, Queued: a.Queued}
	switch {
	case a.Executing > 0:
		e.Phase = "running"
	case a.Queued > 0:
		e.Phase, e.Reason, e.PhaseSince = "queued", cmp.Or(a.Reason, "capacity"), a.Since
		if a.Started {
			e.Phase = "waiting"
		}
	case a.Started:
		e.Phase, e.Reason = "running", "orchestration"
	default:
		e.Phase, e.Reason = "queued", "starting"
	}
	return e
}

// ProjectLive applies the live overlay only to active rows, after authorization and the
// stale-heartbeat cutoff. Terminal records always beat racing scheduler reads.
func (s Service) ProjectLive(rows []Summary) {
	var ids []string
	for i := range rows {
		r := &rows[i]
		if r.Status == "waiting" {
			r.Phase = "waiting"
		}
		if s.Live != nil && (r.Status == "running" || r.Status == "waiting") {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) == 0 {
		return
	}
	live := s.Live(ids)
	for i := range rows {
		r := &rows[i]
		// A wake can be gated before replay claims the pending signal.
		// Otherwise a suspension wins over a stale or starting worker.
		e, ok := live[r.ID]
		if ok && (r.Status == "running" || r.Status == "waiting" && e.Reason == "run_group") {
			r.Execution = e
		}
	}
}

// A phase predicate must precede the cursor boundary. Fetch only candidate
// lifecycles in bounded batches; e.g. a waiting page can contain both durable
// sleepers and live runs between attempts. Never load a graph to filter it.
func (s Service) phasePage(ctx context.Context, q PageQuery) (Page, error) {
	if q.Limit < 1 {
		return Page{}, errors.New("page limit must be positive")
	}
	phase, limit := q.Phase, q.Limit
	q.Phase, q.Status = "", "running"
	if phase == "waiting" {
		q.Status = "active"
	}
	q.Limit = max(limit, 50)
	result := Page{Runs: make([]Summary, 0, min(limit, 256))}
	for {
		page, err := s.page(ctx, q)
		if err != nil {
			return Page{}, err
		}
		s.ProjectLive(page.Runs)
		if !page.RefreshAt.IsZero() && (result.RefreshAt.IsZero() || page.RefreshAt.Before(result.RefreshAt)) {
			result.RefreshAt = page.RefreshAt
		}
		for _, row := range page.Runs {
			if cmp.Or(row.Phase, row.Status) != phase {
				continue
			}
			if len(result.Runs) == limit {
				last := result.Runs[limit-1]
				result.Next = &Cursor{StartedAt: last.StartedAt, ID: last.ID}
				return result, nil
			}
			result.Runs = append(result.Runs, row)
		}
		if page.Next == nil {
			return result, nil
		}
		q.Before = page.Next
	}
}

func (s Service) execution(id string, t *engine.Trace) Execution {
	if t.Status != "running" && t.Status != "waiting" {
		return Execution{}
	}
	if s.Live != nil || t.Status == "waiting" {
		rows := []Summary{{ID: id, Status: t.Status, Execution: Execution{Reason: t.WaitReason()}}}
		s.ProjectLive(rows)
		return rows[0].Execution
	}
	// Standalone inspection has no scheduler connection. Use only the
	// journal and the progress already merged into the inspected trace.
	var a scheduler.Activity
	for i := range t.Nodes {
		n := &t.Nodes[i]
		if n.Kind != "step" {
			continue
		}
		a.Started = a.Started || n.CompletedAttempts != 0
		switch n.Status {
		case "running":
			a.Executing++
		case engine.Ready, engine.Dispatched:
			a.Queued++
			if a.Since == 0 || n.QueuedAt < a.Since {
				a.Since = n.QueuedAt
			}
		}
	}
	return Project(a)
}
