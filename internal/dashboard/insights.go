package dashboard

import (
	"context"
	"net/http"
	"strconv"
	"time"

	"nebula/internal/insights"
)

type Insights struct {
	Simulation http.Handler
	Storage    func(context.Context) (any, error)
	Service    insights.Service
	System     func(ctx context.Context, from, to int64) (insights.System, error)
	Revision   func(context.Context) (int64, error) // excludes analytics-only writes
}

func (i Insights) routes(mux *http.ServeMux) {
	if i.Simulation != nil {
		mux.Handle("/api/simulations", i.Simulation)
	}
	if i.Storage != nil {
		mux.HandleFunc("GET /api/storage", func(w http.ResponseWriter, r *http.Request) {
			report, err := i.Storage(r.Context())
			respond(w, report, err)
		})
	}
	mux.HandleFunc("GET /api/insights", func(w http.ResponseWriter, r *http.Request) {
		q, ok := Window(w, r)
		if !ok {
			return
		}
		params := r.URL.Query()
		if mode := params.Get("recent"); mode == "1" || mode == "recovered" {
			q.RecoveredOnly = mode == "recovered"
			recent, err := i.Service.Recent(r.Context(), q)
			respondRun(w, r, map[string][]insights.Run{"recent": recent}, err)
			return
		}
		if params.Get("explore") == "1" {
			report, err := i.Service.Explore(r.Context(), q, params.Get("previous") == "1")
			respondRun(w, r, report, err)
			return
		}
		report, err := i.Service.Overview(r.Context(), q)
		respond(w, report, err)
	})
	mux.HandleFunc("GET /api/insights/system", func(w http.ResponseWriter, r *http.Request) {
		q, ok := Window(w, r)
		if !ok {
			return
		}
		report, err := i.System(r.Context(), q.From, q.To)
		respond(w, report, err)
	})
	mux.HandleFunc("GET /api/insights/run", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "expected a run ID", 400)
			return
		}
		report, err := i.Service.Analyze(r.Context(), id)
		respond(w, report, err)
	})
	mux.HandleFunc("GET /api/insights/previous", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "expected a run ID", 400)
			return
		}
		previous, err := i.Service.Store.PreviousSuccess(r.Context(), id)
		respondRun(w, r, map[string]string{"id": previous}, err)
	})
	mux.HandleFunc("GET /api/insights/compare", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("first") == "" || q.Get("second") == "" {
			http.Error(w, "expected two run IDs", 400)
			return
		}
		report, err := i.Service.Compare(r.Context(), q.Get("first"), q.Get("second"))
		respond(w, report, err)
	})
}

// Window parses the shared history filters for insights and simulations.
func Window(w http.ResponseWriter, r *http.Request) (insights.Query, bool) {
	q := r.URL.Query()
	parse := func(key string, fallback int64) int64 {
		if !q.Has(key) {
			return fallback
		}
		t, err := strconv.ParseInt(q.Get(key), 10, 64)
		if err != nil {
			return -1
		}
		return t
	}
	to := parse("to", time.Now().UnixMicro())
	from := parse("from", to-(24*time.Hour).Microseconds())
	if from < 0 || from >= to || to-from > (366*24*time.Hour).Microseconds() || to > 1<<53-1 {
		http.Error(w, "expected a positive time range of at most 366 days in Unix microseconds", 400)
		return insights.Query{}, false
	}
	return insights.Query{From: from, To: to, Project: q.Get("project"), Pipeline: q.Get("pipeline")}, true
}
