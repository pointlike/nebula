package dashboard

import (
	"cmp"
	"context"
	"net/http"
	"time"

	"nebula/internal/history"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

type fleetSummary struct {
	Agents int `json:"agents"`
	Slots  int `json:"slots"`
	Used   int `json:"used"`
}

type overview struct {
	runs.Page
	At           int64                       `json:"at"`
	Labels       map[string]history.RunLabel `json:"labels,omitempty"`
	Running      int                         `json:"running"`
	Queued       int                         `json:"queued"`
	Waiting      int                         `json:"waiting"`
	Executing    int                         `json:"executing"`
	Oldest       int64                       `json:"oldest,omitempty"`
	Signals      int                         `json:"signals"`
	Blocked      int                         `json:"blocked"`
	Interrupted  int                         `json:"interrupted"`
	Signal       *runs.Summary               `json:"signal,omitempty"`
	Blocker      *runs.Summary               `json:"blocker,omitempty"`
	Interruption *runs.Summary               `json:"interruption,omitempty"`
	Failures     []runs.Summary              `json:"failures,omitempty"`
	Fleet        *fleetSummary               `json:"fleet,omitempty"`
}

func since(r runs.Summary) int64 { return cmp.Or(r.PhaseSince, r.StartedAt) }

func (o *overview) observe(r runs.Summary) {
	switch cmp.Or(r.Phase, r.Status) {
	case "interrupted":
		o.Interrupted++
		if o.Interruption == nil || o.Interruption.StartedAt < r.StartedAt {
			o.Interruption = &r
		}
	case "running":
		o.Running++
		o.Executing += r.Executing
	case "queued":
		o.Queued++
		if o.Oldest == 0 || since(r) < o.Oldest {
			o.Oldest = since(r)
		}
	case "waiting":
		o.Waiting++
		if r.Reason == "signal" {
			o.Signals++
			if o.Signal == nil || o.Signal.WakeAt > r.WakeAt {
				o.Signal = &r
			}
		}
	}
	// A timer, a handoff to a worker and a normal startup aren't blockers.
	if r.Queued > 0 && r.Executing == 0 && r.Reason != "dispatching" || r.Reason == "run_group" {
		o.Blocked++
		if o.Blocker == nil || since(r) < since(*o.Blocker) {
			o.Blocker = &r
		}
	}
}

// OverviewRoutes requires a coordinator inbox. Both audiences can see their
// authorized runs; only the administrator mux supplies a fleet sampler.
func OverviewRoutes(mux *http.ServeMux, service runs.Service, db *history.Store, fleet func() scheduler.Stats) {
	mux.HandleFunc("GET /api/runs/meta", func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		if !access(ctx).valid() {
			forbidden(w)
			return
		}
		q, ok := listQuery(w, r)
		if !ok {
			return
		}
		if !q.History {
			http.Error(w, "expected history=1", http.StatusBadRequest)
			return
		}
		var meta struct {
			Labels map[string]history.RunLabel `json:"labels,omitempty"`
			Counts *history.RunCounts          `json:"counts,omitempty"`
		}
		page, err := service.Page(ctx, q)
		if err == nil {
			meta.Labels, err = db.RunLabels(ctx, page.Runs)
		}
		if err == nil && q.Before == nil && page.Next == nil && q.Status == "" && q.Phase == "" {
			meta.Counts = history.CountsForPage(page.Runs)
		} else if err == nil {
			// Even an indexed aggregate may be expensive on a large history.
			// Let the page labels through if the optional counts run over budget.
			countCtx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
			defer cancel()
			meta.Counts, err = db.HistoryCounts(countCtx, q, service.ProjectLive)
			if countCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
				meta.Counts, err = nil, nil
			}
		}
		respondRun(w, r, meta, err)
	})
	mux.HandleFunc("GET /api/overview", func(w http.ResponseWriter, r *http.Request) {
		q, ok := pageQuery(w, r)
		if !ok {
			return
		}
		ctx := r.Context()
		now := time.Now()
		o := overview{At: now.UnixMicro()}
		var err error
		o.Page, err = service.Page(ctx, q)
		if err == nil {
			o.Failures, err = db.RecentFailures(ctx, q.Scope, q.Project, now)
		}
		if err == nil {
			err = db.OpenRuns(ctx, q.Scope, q.Project, func(batch []runs.Summary) {
				service.ProjectLive(batch)
				for _, run := range batch {
					o.observe(run)
				}
			})
		}
		if err == nil {
			visible := append(o.Runs, o.Failures...)
			if o.Signal != nil {
				visible = append(visible, *o.Signal)
			}
			o.Labels, err = db.RunLabels(ctx, visible)
		}
		if fleet != nil && q.Scope == nil {
			s := fleet()
			o.Fleet = &fleetSummary{Agents: s.Agents, Slots: s.Slots, Used: s.Active}
		}
		respondRun(w, r, o, err)
	})
	// History changes much less often than placement. Keep its time range
	// independent of the recent-runs cursor and status filter.
	mux.HandleFunc("GET /api/overview/activity", func(w http.ResponseWriter, r *http.Request) {
		v := r.URL.Query()
		hours, buckets := 24, 24
		switch v.Get("hours") {
		case "6":
			hours, buckets = 6, 12
		case "", "24":
		case "168":
			hours, buckets = 168, 7
		default:
			http.Error(w, "expected 6, 24 or 168 hours", http.StatusBadRequest)
			return
		}
		ctx := r.Context()
		to := time.Now().UnixMicro()
		from := to - (time.Duration(hours) * time.Hour).Microseconds()
		series, err := db.Outcomes(ctx, access(ctx).scope(), v.Get("project"), from, to, buckets)
		respondRun(w, r, struct {
			From   int64                   `json:"from"`
			To     int64                   `json:"to"`
			Series []history.OutcomeBucket `json:"series"`
		}{from, to, series}, err)
	})
}
