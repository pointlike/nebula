// Package dashboard serves the embedded local run inspector.
package dashboard

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"nebula/internal/forecast"
	"nebula/internal/history"
	"nebula/internal/runs"
)

//go:embed dist
var assets embed.FS

func Handler(service runs.Service, database string) http.Handler {
	return handler(service, database, nil, false, nil)
}

func WithInsights(service runs.Service, database string, api *Insights) http.Handler {
	return handler(service, database, nil, false, api)
}

// CoordinatorHandler is mounted behind the coordinator's host and credential checks.
func CoordinatorHandler(service runs.Service, database string, catalogVersion func() uint64, runner bool, api *Insights) http.Handler {
	return handler(service, database, catalogVersion, runner, api)
}

func handler(service runs.Service, database string, catalogVersion func() uint64, runner bool, api *Insights) http.Handler {
	mux := http.NewServeMux()
	revision := service.Store.Revision
	if api != nil && api.Revision != nil {
		revision = api.Revision
	}
	if api != nil && !runner {
		api.routes(mux)
		if catalogVersion != nil {
			mux.HandleFunc("GET /api/insights/revisions", api.revisions)
		}
	}
	files, _ := fs.Sub(assets, "dist")
	mux.Handle("/", http.FileServerFS(files))
	if catalogVersion == nil {
		// The embedded app probes for a session before opening any streams.
		// Standalone has no identity; the coordinator owns its own /api/me.
		mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNoContent)
		})
	}
	mux.HandleFunc("GET /api/runs", func(w http.ResponseWriter, r *http.Request) {
		q, ok := listQuery(w, r)
		if !ok {
			return
		}
		page, err := service.Page(r.Context(), q)
		respondRun(w, r, page, err)
	})
	var pages eventPages
	mux.HandleFunc("GET /api/events", func(w http.ResponseWriter, r *http.Request) {
		q, ok := listQuery(w, r)
		if ok {
			pages.stream(w, r, service, database, catalogVersion, runner, revision, q)
		}
	})
	var observer forecast.Observer
	if api != nil {
		observer = api.Forecast
	}
	mux.HandleFunc("GET /api/run", inspect(service, observer))
	mux.HandleFunc("GET /api/attempts", func(w http.ResponseWriter, r *http.Request) {
		id := r.URL.Query().Get("id")
		if id == "" {
			http.Error(w, "expected a run ID", http.StatusBadRequest)
			return
		}
		if _, ok := checkRun(w, r, id); !ok {
			return
		}
		store, ok := service.Store.(interface {
			Attempts(context.Context, string, *runs.Scope) ([]history.RunAttempt, error)
		})
		if !ok {
			http.NotFound(w, r)
			return
		}
		ctx := r.Context()
		attempts, err := store.Attempts(ctx, id, access(ctx).scope())
		respondRun(w, r, struct {
			Attempts []history.RunAttempt `json:"attempts"`
		}{attempts}, err)
	})
	mux.HandleFunc("GET /api/lineage", func(w http.ResponseWriter, r *http.Request) {
		q, ok := pageQuery(w, r)
		if !ok {
			return
		}
		var after int
		var err error
		if v := r.URL.Query(); v.Has("after") {
			after, err = strconv.Atoi(v.Get("after"))
		}
		if q.ID == "" || err != nil || after < 0 {
			http.Error(w, "expected a run ID and a nonnegative invocation cursor", http.StatusBadRequest)
			return
		}
		grant, ok := checkRun(w, r, q.ID)
		if !ok {
			return
		}
		store, ok := service.Store.(interface {
			Lineage(context.Context, history.LineageQuery) (history.RunLink, error)
		})
		if !ok {
			http.NotFound(w, r)
			return
		}
		ctx := r.Context()
		root, err := store.Lineage(ctx, history.LineageQuery{ID: q.ID, Scope: q.Scope,
			After: after, Limit: q.Limit, Artifacts: grant == nil || grant.CanReadArtifacts})
		if err == nil && service.Live != nil {
			// Only the already authorized links on this page may be sampled.
			var ids []string
			links := make([]*history.RunLink, 0, len(root.Children)+1)
			add := func(link *history.RunLink) {
				if link != nil && link.Status == "running" {
					ids = append(ids, link.ID)
					links = append(links, link)
				}
			}
			add(root.Parent)
			for i := range root.Children {
				add(&root.Children[i])
			}
			if len(ids) != 0 {
				phases := service.Live(ids)
				for _, link := range links {
					link.Phase = phases[link.ID].Phase
				}
			}
		}
		if err == nil && q.Scope != nil {
			// Artifact grants are independent of run visibility, on both ends.
			root.Related = slices.DeleteFunc(root.Related, func(link history.RelatedRun) bool {
				if !strings.HasPrefix(link.Kind, "artifact-") {
					return false
				}
				target, err := access(ctx).Check(ctx, link.ID)
				return err != nil || !target.CanReadArtifacts
			})
		}
		respondRun(w, r, root.Lineage, err)
	})
	mux.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		var after int64
		if q.Has("after") {
			n, err := strconv.ParseInt(q.Get("after"), 10, 64)
			if err != nil || n < 0 {
				http.Error(w, "invalid log cursor", http.StatusBadRequest)
				return
			}
			after = n
		}
		id := q.Get("id")
		grant, ok := checkRun(w, r, id)
		if !ok {
			return
		}
		if grant != nil && !grant.CanReadLogs {
			forbidden(w)
			return
		}
		if q.Has("invocation") || q.Has("attempt") {
			invocation, e1 := strconv.Atoi(q.Get("invocation"))
			attempt, e2 := strconv.Atoi(q.Get("attempt"))
			if e1 != nil || e2 != nil || invocation < 1 || attempt < 1 || q.Has("after") {
				http.Error(w, "expected a positive invocation and attempt without a cursor", http.StatusBadRequest)
				return
			}
			output, err := service.Store.AttemptOutput(r.Context(), id, invocation, attempt)
			respondRun(w, r, output, err)
			return
		}
		page, err := service.Store.Logs(r.Context(), id, after)
		respondRun(w, r, page, err)
	})
	mux.HandleFunc("POST /api/cancel", func(w http.ResponseWriter, r *http.Request) {
		// Require same-origin JavaScript; cross-site forms cannot set this.
		if r.Header.Get("X-Nebula-Action") != "cancel" {
			http.Error(w, "missing cancellation header", http.StatusForbidden)
			return
		}
		id := r.URL.Query().Get("id")
		grant, ok := checkRun(w, r, id)
		if !ok {
			return
		}
		if grant != nil && !grant.CanCancel {
			forbidden(w)
			return
		}
		ok, err := service.Cancel(r.Context(), id)
		if err == nil && !ok {
			http.Error(w, "Run is no longer active", http.StatusConflict)
			return
		}
		respondRun(w, r, ok, err)
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		if catalogVersion == nil && host != "localhost" && host != "127.0.0.1" {
			http.Error(w, "expected a local host", http.StatusForbidden)
			return
		}
		w.Header().Set("Content-Security-Policy", "default-src 'self'; style-src 'self' 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		if !access(r.Context()).valid() {
			forbidden(w)
			return
		}
		mux.ServeHTTP(w, r)
	})
}

func respond(w http.ResponseWriter, body any, err error) {
	if errors.Is(err, runs.ErrNotFound) {
		http.Error(w, err.Error(), http.StatusNotFound)
	} else if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
	} else {
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(body)
	}
}

// Only the Runs list opts into global history semantics. In particular a
// project/pipeline pair elsewhere still means the catalog launch list.
func listQuery(w http.ResponseWriter, r *http.Request) (runs.PageQuery, bool) {
	q, ok := pageQuery(w, r)
	if !ok {
		return q, false
	}
	v := r.URL.Query()
	if v.Get("history") != "1" {
		return q, true
	}
	q.History, q.Source, q.Revision = true, v.Get("source"), v.Get("revision")
	switch q.Source {
	case "", "manual", "schedule", "pipeline", "submission", "trigger", "child":
	default:
		http.Error(w, "invalid run source", http.StatusBadRequest)
		return q, false
	}
	if v.Has("since") {
		var err error
		q.Since, err = strconv.ParseInt(v.Get("since"), 10, 64)
		if err != nil || q.Since < 0 {
			http.Error(w, "invalid run start time", http.StatusBadRequest)
			return q, false
		}
	}
	return q, true
}

func pageQuery(w http.ResponseWriter, r *http.Request) (runs.PageQuery, bool) {
	v := r.URL.Query()
	q := runs.PageQuery{Limit: 50, Scope: access(r.Context()).scope(), ID: v.Get("id"), Project: v.Get("project"), Pipeline: v.Get("pipeline"),
		Search: v.Get("q"), Status: v.Get("status"), Phase: v.Get("phase")}
	if q.Status != "" && q.Phase != "" {
		http.Error(w, "choose either status or phase", http.StatusBadRequest)
		return q, false
	}
	switch q.Phase {
	case "", "queued", "running", "waiting", "passed", "failed", "canceled", "interrupted":
	default:
		http.Error(w, "invalid run phase", http.StatusBadRequest)
		return q, false
	}
	if v.Has("limit") {
		q.Limit, _ = strconv.Atoi(v.Get("limit"))
	}
	if q.Limit < 1 || q.Limit > 200 {
		http.Error(w, "expected a page size between 1 and 200", http.StatusBadRequest)
		return q, false
	}
	if v.Has("before") || v.Has("beforeID") {
		start, err := strconv.ParseInt(v.Get("before"), 10, 64)
		if err != nil || v.Get("beforeID") == "" {
			http.Error(w, "invalid run cursor", http.StatusBadRequest)
			return q, false
		}
		q.Before = &runs.Cursor{StartedAt: start, ID: v.Get("beforeID")}
	}
	return q, true
}

type snapshot struct {
	runs.Page
	Database    string        `json:"database"`
	Coordinator bool          `json:"coordinator,omitempty"`
	Catalog     uint64        `json:"catalog,omitempty"`
	Runner      bool          `json:"runner"`
	Selected    *runs.Summary `json:"selected,omitempty"`
}

// Each connection starts with a self-contained snapshot. If membership and
// order are stable, send just the rows that changed. On reconnect the client
// never has to recover lost deltas or supply an event counter.
func (s snapshot) message(prev *snapshot) any {
	if prev == nil || prev.Catalog != s.Catalog || !same(prev.Next, s.Next) ||
		(prev.Selected == nil) != (s.Selected == nil) ||
		len(prev.Runs) != len(s.Runs) {
		return s
	}
	var updates []runs.Summary
	for i, run := range s.Runs {
		if run.ID != prev.Runs[i].ID {
			return s
		}
		if run != prev.Runs[i] {
			updates = append(updates, run)
		}
	}
	var selected *runs.Summary
	if !same(prev.Selected, s.Selected) {
		selected = s.Selected
	}
	if len(updates) == 0 && selected == nil {
		return nil
	}
	return struct {
		Updates  []runs.Summary `json:"updates"`
		Selected *runs.Summary  `json:"selected,omitempty"`
	}{updates, selected}
}

func same[T comparable](a, b *T) bool {
	return a == b || a != nil && b != nil && *a == *b
}

// Poll a single SQLite counter while idle, refreshing active runs on
// heartbeat expiry even after a crash. A pinned run can leave the window.
func (pages *eventPages) stream(w http.ResponseWriter, r *http.Request, service runs.Service, database string, catalogVersion func() uint64, runner bool, revision func(context.Context) (int64, error), q runs.PageQuery) {
	ctx := r.Context()
	a := access(ctx)
	if q.Scope != nil {
		database = ""
	}
	watch, delta := r.URL.Query().Get("watch"), r.URL.Query().Has("delta")
	w.Header().Set("Content-Type", "text/event-stream")
	controller := http.NewResponseController(w)
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()
	var previous int64 = -1
	var current, previousCatalog uint64
	var last *snapshot
	var check time.Time
	for a.valid() {
		version, err := revision(ctx)
		if err != nil {
			return
		}
		if catalogVersion != nil {
			current = catalogVersion()
		}
		if current != previousCatalog || version != previous || (!check.IsZero() && time.Now().After(check)) {
			page, err := pages.load(ctx, service, q, version, current)
			if err != nil {
				return
			}
			s := snapshot{Page: page, Database: database, Coordinator: catalogVersion != nil, Catalog: current, Runner: runner}
			check = page.RefreshAt
			if watch != "" && !slices.ContainsFunc(page.Runs, func(x runs.Summary) bool { return x.ID == watch }) {
				pinned, err := service.Page(ctx, runs.PageQuery{Scope: q.Scope, ID: watch, Limit: 1})
				if err != nil {
					return
				}
				if len(pinned.Runs) != 0 {
					s.Selected = &pinned.Runs[0]
					if !pinned.RefreshAt.IsZero() && (check.IsZero() || pinned.RefreshAt.Before(check)) {
						check = pinned.RefreshAt
					}
				}
			}
			previous, previousCatalog = version, current
			if msg := s.message(last); msg != nil {
				data, err := json.Marshal(msg)
				if err != nil || !a.valid() {
					return
				}
				if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil || controller.Flush() != nil {
					return
				}
			}
			if delta {
				last = &s
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
