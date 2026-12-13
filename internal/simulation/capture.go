package simulation

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"

	"nebula/internal/engine"
	"nebula/internal/insights"
	"nebula/internal/scheduler"
)

// Capture reconstructs a portable workload from the public journals of terminal
// runs started in q. Fleet snapshots on input use absolute Unix microseconds.
// The limit counts runs and steps together; zero selects one million.
func Capture(ctx context.Context, store insights.Store, q insights.Query, fleet []FleetChange, limit int) (*Workload, error) {
	if q.From < 0 || q.From >= q.To {
		return nil, insights.ErrInvalidRange
	}
	if limit == 0 {
		limit = 1_000_000
	}
	if limit < 0 {
		return nil, errors.New("expected a nonnegative capture limit")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	runs, err := scanCaptureRuns(ctx, store, q, limit)
	if err != nil {
		return nil, err
	}
	w := &Workload{Version: Version, FromUs: q.From, DurationUs: q.To - q.From, Runs: make([]Run, len(runs))}
	c := capture{groups: make(map[string]string), warnings: make(map[string]bool)}
	if err := c.fleet(w, fleet); err != nil {
		return nil, err
	}
	var policies map[string]RunPolicy
	if source, ok := store.(interface {
		SimulationPolicies(context.Context, int64, int64) (map[string]RunPolicy, int, error)
	}); ok {
		policies, w.Rejected, err = source.SimulationPolicies(ctx, q.From, q.To)
		if err != nil {
			return nil, captureReadError{"could not read coordinator admission samples; check history or select a smaller window", err}
		}
	}
	if policies == nil && w.Rejected == 0 {
		c.warn("Coordinator policy and rejection history unavailable.")
	}
	if w.Rejected > 0 && (q.Project != "" || q.Pipeline != "") {
		c.warn("The rejection count covers all submissions in the window; rejected submissions have no pipeline metadata.")
	}
	for i := range runs {
		m := &runs[i]
		p, ok := policies[m.id]
		if !ok {
			c.warn("Missing run policy samples: assuming default scheduling, no per-run cap and unrestricted placement.")
		} else if p.SubmittedUs > 0 && p.SubmittedUs <= m.start {
			m.arrival = max(p.SubmittedUs, q.From)
			if p.SubmittedUs < q.From {
				c.warn("Submissions preceding the window start at its boundary.")
			}
		} else {
			c.warn("Missing or inconsistent submission times: using engine start times.")
		}
	}
	slices.SortFunc(runs, func(a, b captureRun) int {
		return cmp.Or(cmp.Compare(a.arrival, b.arrival), cmp.Compare(a.start, b.start), cmp.Compare(a.id, b.id))
	})

	remaining := limit - len(runs)
	for i, m := range runs {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		events, err := store.InspectEvents(ctx, m.id, false)
		if err != nil {
			return nil, captureReadError{fmt.Sprintf("could not read journal for selected run %d", i+1), err}
		}
		p := policies[m.id]
		r := &w.Runs[i]
		r.Policy, r.Parallelism, r.Scope = p.Policy, p.Parallelism, p.Scope
		if p.Scope != nil && p.Scope.BindingUses != nil {
			// Replay placement, never a principal's live authorization filter.
			r.Scope = &scheduler.Scope{Agents: p.Scope.Agents}
		}
		r.AtUs, r.Pipeline = m.arrival-q.From, m.pipeline
		if m.project != "" {
			r.Pipeline = m.project + "/" + m.pipeline
		}
		if len(events) == 0 && m.status == "failed" && !m.hasSteps {
			// A rejected launch has a final projection but no engine journal.
			// LaunchFailure would also read the private failure message.
			r.Outcome, r.ObservedUs = m.status, m.duration+(m.start-m.arrival)
			c.warn("Failures without an engine journal are modeled as fixed launch delays.")
		} else {
			t, err := engine.Inspect(events)
			if err != nil || t.Status != m.status || t.StartedAt != m.start {
				// Inspection errors can include signal keys.
				return nil, fmt.Errorf("invalid or inconsistent journal for selected run %d", i+1)
			}
			if m.project == "" && len(t.Nodes) != 0 {
				if t.Nodes[0].Kind == "signal" {
					r.Pipeline = "signal"
				} else if r.Pipeline == "" {
					r.Pipeline = t.Nodes[0].Name
				}
			}
			r.Outcome, r.ObservedUs = t.Status, t.DurationUs+(m.start-m.arrival)
			if !c.graph(r, &t, events, m.arrival, remaining) {
				return nil, captureLimit(limit)
			}
		}
		if r.Pipeline == "" {
			r.Pipeline = "standalone"
			c.warn("Some standalone runs have no recorded entry name.")
		}
		if len(r.Steps) == 0 {
			r.Steps = []Step{{Name: "wait", Wait: true, DurationUs: r.ObservedUs}}
			r.TailUs = 0
		}
		remaining -= len(r.Steps)
		if remaining < 0 {
			return nil, captureLimit(limit)
		}
	}
	if c.agents != nil {
		if err := c.infer(w); err != nil {
			return nil, err
		}
	}
	w.Warnings = slices.Sorted(maps.Keys(c.warnings))
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return w, nil
}

func captureLimit(limit int) error {
	return fmt.Errorf("workload exceeds capture limit of %d runs and steps; select a smaller window", limit)
}

func scanCaptureRuns(ctx context.Context, store insights.Store, q insights.Query, limit int) ([]captureRun, error) {
	// ScanStats holds a database cursor. Retain neither its step distributions
	// nor any open rows when looking up individual journals.
	var runs []captureRun
	scan, cancel := context.WithCancel(ctx)
	defer cancel()
	// Each row contributes at least the run and one work or wait step.
	// The projection counts step invocations, but not joins or timers;
	// check the exact graph size again when materializing it.
	left := limit
	err := store.ScanStats(scan, q, func(p insights.Projection) {
		if left < 0 {
			return
		}
		switch p.Status {
		case "passed", "failed", "canceled":
		default:
			return
		}
		left-- // the run
		if len(p.Steps) == 0 {
			left-- // at least one wait
		}
		for _, d := range p.Steps {
			if d != nil && d.Count > 0 && left >= 0 {
				left -= d.Count
			}
		}
		if left < 0 {
			cancel()
			return
		}
		runs = append(runs, captureRun{
			id: p.ID, project: p.Project, pipeline: p.Pipeline, status: p.Status,
			start: p.StartedAt, duration: p.DurationUs, arrival: p.StartedAt, hasSteps: len(p.Steps) != 0,
		})
	})
	if left < 0 {
		return nil, captureLimit(limit)
	}
	if err != nil {
		return nil, captureReadError{"could not read terminal run statistics", err}
	}
	return runs, nil
}

// History diagnostics may contain a private run ID. Keep the cause available
// for errors.Is without exposing it through the public capture endpoint.
type captureReadError struct {
	message string
	cause   error
}

func (e captureReadError) Error() string { return e.message }
func (e captureReadError) Unwrap() error { return e.cause }

type captureRun struct {
	id, project, pipeline, status string
	start, duration, arrival      int64
	hasSteps                      bool
}

type capture struct {
	groups   map[string]string
	warnings map[string]bool
	agents   map[string]*observedAgent
}

func (c *capture) warn(s string) { c.warnings[s] = true }

// Concurrency selectors can interpolate private arguments. Only equality
// across calls (including across runs) matters for scheduling.
func (c *capture) options(o *scheduler.Options) *scheduler.Options {
	if o == nil || o.Concurrency.Group == "" {
		return o
	}
	key := o.Concurrency.Group
	if c.groups[key] == "" {
		c.groups[key] = "group-" + strconv.Itoa(len(c.groups)+1)
	}
	opt := *o
	opt.Concurrency.Group = c.groups[key]
	return &opt
}
