package dashboard

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"nebula/internal/forecast"
	"nebula/internal/insights"
	"nebula/internal/maintenance"
)

type storageReports interface {
	Inspect(context.Context) (maintenance.Report, error)
	Plan(context.Context, maintenance.Settings) (maintenance.Plan, error)
}

type Insights struct {
	Forecast   forecast.Observer
	Simulation http.Handler
	Storage    storageReports
	Service    insights.Service
	System     func(ctx context.Context, from, to int64) (insights.System, error)
	Revision   func(context.Context) (int64, error) // excludes analytics-only writes
}

func (i Insights) revisions(w http.ResponseWriter, r *http.Request) {
	q, ok := Window(w, r)
	if !ok {
		return
	}
	params := r.URL.Query()
	report, err := i.Service.Revisions(r.Context(), q, params.Get("baseRevision"), params.Get("candidateRevision"))
	if errors.Is(err, insights.ErrRevisionSelection) {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	respondRun(w, r, report, err)
}

func (i Insights) routes(mux *http.ServeMux) {
	if i.Simulation != nil {
		mux.Handle("/api/simulations", i.Simulation)
	}
	if i.Storage != nil {
		scan := storageHandler(i.Storage)
		mux.Handle("GET /api/storage", scan)
		mux.Handle("POST /api/storage/plan", scan)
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

// Reports and previews share a single scan budget. Read the small policy
// before admission so a slow request body cannot hold the scanner.
func storageHandler(store storageReports) http.Handler {
	busy := make(chan struct{}, 1)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var settings maintenance.Settings
		var err error
		if r.Method == http.MethodPost {
			if r.Header.Get("X-Nebula-Action") != "schedule" {
				http.Error(w, "missing action header", http.StatusForbidden)
				return
			}
			if r.URL.RawQuery != "" {
				http.Error(w, "expected retention settings in the body only", http.StatusBadRequest)
				return
			}
			rc := http.NewResponseController(w)
			rc.SetReadDeadline(time.Now().Add(5 * time.Second))
			settings, err = retentionSettings(http.MaxBytesReader(w, r.Body, 4<<10))
			rc.SetReadDeadline(time.Time{})
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
		}
		select {
		case busy <- struct{}{}:
			defer func() { <-busy }()
		default:
			w.Header().Set("Retry-After", "1")
			http.Error(w, "another storage scan is running", http.StatusTooManyRequests)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		var body any
		if r.Method == http.MethodPost {
			body, err = store.Plan(ctx, settings)
		} else {
			body, err = store.Inspect(ctx)
		}
		switch {
		case !access(ctx).valid():
			forbidden(w)
		case errors.Is(err, maintenance.ErrInvalidRetention):
			http.Error(w, err.Error(), http.StatusBadRequest)
		case ctx.Err() == context.DeadlineExceeded:
			http.Error(w, "storage scan timed out; use the offline CLI", http.StatusGatewayTimeout)
		default:
			respond(w, body, err)
		}
	})
}

// Decode exact, unique keys. A struct decoder silently accepts nulls,
// differently cased aliases and repeated rules.
func retentionSettings(body io.Reader) (maintenance.Settings, error) {
	var s maintenance.Settings
	d := json.NewDecoder(body)
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return s, errors.New("expected a retention settings object")
	}
	fields := map[string]any{
		"runs": &s.Runs, "logs": &s.Logs, "previews": &s.Previews,
		"revisions": &s.Revisions, "unusedArtifacts": &s.UnusedArtifacts, "keepLast": &s.KeepLast,
	}
	for d.More() {
		key, err := d.Token()
		name, ok := key.(string)
		dst := fields[name]
		if err != nil || !ok || dst == nil {
			return s, errors.New("unknown or duplicate retention setting")
		}
		delete(fields, name)
		if err := d.Decode(&dst); err != nil || dst == nil {
			return s, errors.New("invalid value for retention." + name)
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') || d.Decode(new(json.RawMessage)) != io.EOF {
		return s, errors.New("expected one retention settings object of at most 4 KiB")
	}
	return s, nil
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
