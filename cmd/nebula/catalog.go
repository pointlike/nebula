package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nebula/internal/catalog"
	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/project"
	"nebula/internal/runs"
	"nebula/internal/trigger"
)

type catalogAPI struct {
	c           *coordinator
	store       *catalog.Store
	queues      []string
	dirs        []string
	loaded      map[string]watchedProject
	mu          sync.Mutex
	diagnostics []string
	generation  atomic.Uint64
}

type watchedProject struct {
	project.Project
	issue string
}

func newCatalogAPI(c *coordinator, dirs []string) *catalogAPI {
	queues := slices.Sorted(maps.Keys(c.cfg.Queues))
	if !slices.Contains(queues, "default") {
		queues = append([]string{"default"}, queues...)
	}
	a := &catalogAPI{c: c, store: c.ledger.Catalog, queues: queues, dirs: dirs, loaded: make(map[string]watchedProject)}
	a.generation.Store(uint64(time.Now().UnixMicro()))
	return a
}

func (a *catalogAPI) version() uint64 { return a.generation.Load() + a.store.Version() }

// Keep the previous good revision runnable on errors. The filesystem is
// consulted only for directories explicitly granted at coordinator startup.
func (a *catalogAPI) refresh() {
	var issues []string
	names := make(map[string]bool)
	for _, dir := range a.dirs {
		last, ok := a.loaded[dir]
		if ok && !names[last.Name] && !last.Changed(dir) {
			if last.Name != "" {
				names[last.Name] = true
			}
			if last.issue != "" {
				issues = append(issues, last.issue)
			}
			continue
		}
		p, err := project.Load(dir)
		if err == nil && names[p.Name] {
			issues = append(issues, fmt.Sprintf("%s: duplicate local project %q", dir, p.Name))
			delete(a.loaded, dir)
			continue
		}
		if err == nil {
			names[p.Name] = true
			ctx, cancel := context.WithTimeout(a.c.ctx, 10*time.Second)
			_, err = a.store.Publish(ctx, p, "local")
			cancel()
		}
		// Keep just the watched file identities. A faulty initializer must
		// not consume another VM timeout every second while the files sit idle.
		p.Pipelines = nil
		p.Config = nil
		watch := watchedProject{Project: p}
		if err != nil {
			watch.issue = fmt.Sprintf("%s: %v", dir, err)
			issues = append(issues, watch.issue)
		}
		a.loaded[dir] = watch
	}
	a.mu.Lock()
	if !slices.Equal(issues, a.diagnostics) {
		a.diagnostics = issues
		a.generation.Add(1)
		for _, issue := range issues {
			fmt.Fprintln(a.c.logs, "project:", issue)
		}
	}
	a.mu.Unlock()
}

func (a *catalogAPI) watch() {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case <-a.c.ctx.Done():
			return
		case <-tick.C:
			a.refresh()
		}
	}
}

func decodeBody[T any](w http.ResponseWriter, r *http.Request, limit int64, value *T) error {
	d := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	d.DisallowUnknownFields()
	if err := d.Decode(&value); err != nil {
		return err
	}
	if value == nil {
		return errors.New("expected a JSON object")
	}
	if d.Decode(new(any)) != io.EOF {
		return errors.New("expected a single JSON document")
	}
	return nil
}

func catalogResponse(w http.ResponseWriter, status int, data any, err error) {
	if err != nil {
		switch {
		case errors.Is(err, sql.ErrNoRows):
			http.Error(w, "pipeline, revision, run or trigger not found", http.StatusNotFound)
		case errors.Is(err, catalog.ErrForbidden), errors.Is(err, trigger.ErrOwner):
			http.Error(w, err.Error(), http.StatusForbidden)
		case errors.Is(err, trigger.ErrConflict), errors.Is(err, catalog.ErrConflict), errors.Is(err, catalog.ErrDisabled), errors.Is(err, engine.ErrConflict), errors.Is(err, engine.ErrIndeterminate):
			http.Error(w, err.Error(), http.StatusConflict)
		default:
			http.Error(w, err.Error(), http.StatusBadRequest)
		}
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(data)
}

const pipelinePath = "/api/pipelines/{project}/{pipeline}"

func (a *catalogAPI) routes(db string, admin bool, api *dashboard.Insights) *http.ServeMux {
	mux := http.NewServeMux()
	service := runs.Service{Store: a.c.store}
	view := dashboard.CoordinatorHandler(service, db, a.version, !admin, api)
	mux.Handle("GET /", view)
	mux.HandleFunc("GET /api/pipelines", func(w http.ResponseWriter, r *http.Request) {
		items, err := a.store.List(r.Context())
		var issues []string
		if admin {
			a.mu.Lock()
			issues = a.diagnostics
			a.mu.Unlock()
		}
		catalogResponse(w, 200, map[string]any{"pipelines": items, "queues": a.queues, "diagnostics": issues, "timeoutMs": a.c.timeout.Milliseconds()}, err)
	})
	mux.HandleFunc("GET /api/pipelines/latest", func(w http.ResponseWriter, r *http.Request) {
		items, err := a.store.List(r.Context())
		if err != nil {
			catalogResponse(w, 0, nil, err)
			return
		}
		skip := r.URL.Query()["skip"]
		latest := make(map[string]runs.Summary)
		for _, p := range items {
			key := p.Project + "/" + p.Pipeline
			if slices.Contains(skip, key) {
				continue
			}
			page, err := service.Page(r.Context(), runs.PageQuery{Project: p.Project, Pipeline: p.Pipeline, Limit: 1})
			if err != nil {
				catalogResponse(w, 0, nil, err)
				return
			}
			if len(page.Runs) > 0 {
				latest[key] = page.Runs[0]
			}
		}
		catalogResponse(w, 200, latest, nil)
	})
	mux.HandleFunc("GET "+pipelinePath+"/stats", func(w http.ResponseWriter, r *http.Request) {
		stats, err := a.c.store.CatalogStats(r.Context(), r.PathValue("project"), r.PathValue("pipeline"))
		catalogResponse(w, 200, stats, err)
	})
	mux.HandleFunc("GET "+pipelinePath, func(w http.ResponseWriter, r *http.Request) {
		revisions, err := a.store.Revisions(r.Context(), r.PathValue("project"), r.PathValue("pipeline"))
		catalogResponse(w, 200, revisions, err)
	})
	mux.HandleFunc("POST "+pipelinePath+"/run", func(w http.ResponseWriter, r *http.Request) {
		a.run(w, r, admin)
	})
	if !admin {
		return mux
	}
	mux.Handle("POST /api/cancel", view)
	mux.HandleFunc("POST /api/resume", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID      string `json:"id"`
			Version int    `json:"version"`
		}
		err := decodeBody(w, r, 4096, &req)
		if err == nil {
			err = a.c.resumeInterrupted(r.Context(), req.ID, req.Version)
		}
		catalogResponse(w, http.StatusAccepted, true, err)
	})
	mux.HandleFunc("GET "+pipelinePath+"/parameters", func(w http.ResponseWriter, r *http.Request) {
		params, err := a.store.Parameters(r.Context(), r.PathValue("project"), r.PathValue("pipeline"), r.URL.Query().Get("run"))
		catalogResponse(w, 200, params, err)
	})
	mux.HandleFunc("GET "+pipelinePath+"/sources", func(w http.ResponseWriter, r *http.Request) {
		files, err := a.store.Sources(r.Context(), r.PathValue("project"), r.PathValue("pipeline"), r.URL.Query().Get("revision"))
		catalogResponse(w, 200, files, err)
	})
	mux.HandleFunc("POST "+pipelinePath+"/settings", a.settings)
	mux.HandleFunc("POST /api/publish", a.publish)
	return mux
}

func (a *catalogAPI) publish(w http.ResponseWriter, r *http.Request) {
	var p project.Project
	if err := decodeBody(w, r, 16<<20, &p); err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	refs, err := a.store.Publish(ctx, p, "published")
	catalogResponse(w, 200, map[string]any{"project": p.Name, "revisions": refs}, err)
}

func (a *catalogAPI) settings(w http.ResponseWriter, r *http.Request) {
	var cfg catalog.Settings
	err := decodeBody(w, r, 4096, &cfg)
	if err == nil && cfg.Queue != "" && !slices.Contains(a.queues, cfg.Queue) {
		err = errors.New("unknown queue")
	}
	if err == nil && cfg.Priority != "" && !slices.Contains([]string{"idle", "low", "normal", "high", "critical"}, cfg.Priority) {
		err = errors.New("invalid priority")
	}
	if err == nil {
		err = a.store.Update(r.Context(), r.PathValue("project"), r.PathValue("pipeline"), cfg)
	}
	catalogResponse(w, 200, true, err)
}

func (a *catalogAPI) run(w http.ResponseWriter, r *http.Request, admin bool) {
	var req struct {
		catalog.Parameters
		From   string `json:"from"`
		Latest bool   `json:"latest"`
		ID     string `json:"id"`
	}
	ctx := r.Context()
	name, key := r.PathValue("project"), r.PathValue("pipeline")
	if err := decodeBody(w, r, 2<<20, &req); err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	if !admin && (req.From != "" || req.ID != "") {
		catalogResponse(w, 0, nil, catalog.ErrForbidden)
		return
	}
	if req.Latest && req.From == "" {
		catalogResponse(w, 0, nil, errors.New("latest requires a prior run"))
		return
	}
	if req.From != "" {
		if req.Revision != "" || len(req.Input) > 0 || req.OverridesExecution() {
			catalogResponse(w, 0, nil, errors.New("cannot combine a prior run with launch parameters"))
			return
		}
		params, err := a.store.Parameters(ctx, name, key, req.From)
		if err != nil {
			catalogResponse(w, 0, nil, err)
			return
		}
		req.Parameters = params
		if req.Latest {
			req.Revision = ""
		}
	}
	launch, err := a.store.Prepare(ctx, name, key, req.Parameters, admin, a.c.timeout)
	if err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	if req.ID == "" {
		req.ID = newRunID()
	}
	if _, err := a.c.launch(req.ID, launch.Program, admission{fresh: true, launch: launch, link: r.Header.Get("traceparent")}); err != nil {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	catalogResponse(w, http.StatusAccepted, map[string]string{"id": req.ID, "status": "accepted"}, nil)
}

func newRunID() string { return "run-" + strings.ToLower(rand.Text()[:12]) }
