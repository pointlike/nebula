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
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"nebula/internal/access"
	"nebula/internal/catalog"
	"nebula/internal/dashboard"
	"nebula/internal/engine"
	"nebula/internal/history"
	"nebula/internal/orchestration"
	"nebula/internal/project"
	"nebula/internal/runs"
	"nebula/internal/trigger"
)

type catalogAPI struct {
	c           *coordinator
	store       *catalog.Store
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
	a := &catalogAPI{c: c, store: c.ledger.Catalog, dirs: dirs, loaded: make(map[string]watchedProject)}
	a.generation.Store(uint64(time.Now().UnixMicro()))
	return a
}

func (a *catalogAPI) version() uint64 {
	// Queue choices can change without a new pipeline revision.
	return a.generation.Load() + a.store.Version() + uint64(a.c.management().Version)
}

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
	return decodeObject(http.MaxBytesReader(w, r.Body, limit), value)
}

func decodeObject[T any](r io.Reader, value *T) error {
	d := json.NewDecoder(r)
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
		case errors.Is(err, sql.ErrNoRows), errors.Is(err, runs.ErrNotFound):
			http.Error(w, "pipeline, revision, run or trigger not found", http.StatusNotFound)
		case errors.Is(err, access.ErrDenied), errors.Is(err, catalog.ErrForbidden), errors.Is(err, trigger.ErrOwner):
			http.Error(w, err.Error(), http.StatusForbidden)
		case errors.Is(err, access.ErrLastAdmin), errors.Is(err, access.ErrManagedGrant), errors.Is(err, trigger.ErrConflict), errors.Is(err, catalog.ErrConflict), errors.Is(err, catalog.ErrDisabled), errors.Is(err, engine.ErrConflict), errors.Is(err, engine.ErrIndeterminate):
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

func pipelineScope(r *http.Request) string {
	return r.PathValue("project") + "/" + r.PathValue("pipeline")
}

func permittedPipeline(w http.ResponseWriter, r *http.Request, action string) bool {
	u := principal(r)
	scope := pipelineScope(r)
	if !project.ValidID(r.PathValue("project")) || !project.ValidID(r.PathValue("pipeline")) || !u.Can(action, scope) {
		http.NotFound(w, r)
		return false
	}
	return true
}

// A history scan can outlive a permission change. Check the original grant
// again before sending data and keep storage errors out of scoped responses.
func catalogHistoryResponse(w http.ResponseWriter, r *http.Request, data any, err error) {
	if !principal(r).Valid() {
		http.Error(w, "access denied", http.StatusForbidden)
		return
	}
	if err != nil {
		http.Error(w, "could not access run history", http.StatusInternalServerError)
		return
	}
	catalogResponse(w, http.StatusOK, data, nil)
}

func pipelineActions(p *access.Policy, name, scope string) []string {
	out := []string{}
	protected := !p.Admin(name) && p.Binding(scope).RunAs != ""
	for _, action := range []string{"view", "run", "operate", "maintain", "logs", "previews", "artifacts", "signal", "publish"} {
		if !p.Can(name, action, scope) {
			continue
		}
		if protected && action == "maintain" {
			continue
		}
		if protected && action == "publish" {
			action = "sources"
		}
		out = append(out, action)
	}
	return out
}

func (a *catalogAPI) routes(db string, admin bool, api *dashboard.Insights) *http.ServeMux {
	mux := http.NewServeMux()
	service := a.c.runService()
	view := dashboard.CoordinatorHandler(service, db, a.version, !admin, api)
	mux.Handle("GET /", view)
	if admin {
		dashboard.OverviewRoutes(mux, service, a.c.store, a.c.scheduler.Stats)
	} else {
		dashboard.OverviewRoutes(mux, service, a.c.store, nil)
	}
	if admin && api != nil && api.Simulation != nil {
		mux.Handle("POST /api/simulations", view)
	}
	if admin && api != nil && api.Storage != nil {
		mux.Handle("POST /api/storage/plan", view)
	}
	mux.HandleFunc("GET /api/pipelines", func(w http.ResponseWriter, r *http.Request) {
		items, err := a.store.List(r.Context())
		u := principal(r)
		permissions := map[string][]string{}
		items = slices.DeleteFunc(items, func(p catalog.Pipeline) bool { return !u.Can("view", p.Project+"/"+p.Pipeline) })
		for i := range items {
			p := &items[i]
			key := p.Project + "/" + p.Pipeline
			if !admin {
				p.AllowRun = u.Can("run", key)
			}
			permissions[key] = pipelineActions(u.Policy, u.Name, key)
		}
		var issues []string
		if admin {
			a.mu.Lock()
			issues = a.diagnostics
			a.mu.Unlock()
		}
		catalogResponse(w, 200, map[string]any{"pipelines": items, "permissions": permissions, "queues": a.c.availableQueues(), "diagnostics": issues, "timeoutMs": a.c.timeout.Milliseconds()}, err)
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
			if !principal(r).Can("view", key) || slices.Contains(skip, key) {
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
	mux.HandleFunc("GET /api/pipelines/recent", func(w http.ResponseWriter, r *http.Request) {
		query, err := url.ParseQuery(r.URL.RawQuery)
		if err != nil || len(query["key"]) > 50 {
			http.Error(w, "expected at most 50 project/pipeline keys", http.StatusBadRequest)
			return
		}
		u := principal(r)
		recent := make(map[string][]history.CatalogRun)
		var keys []string
		for _, key := range query["key"] {
			name, pipeline, _ := strings.Cut(key, "/")
			if !project.ValidID(name) || !project.ValidID(pipeline) {
				http.Error(w, "invalid project/pipeline key", http.StatusBadRequest)
				return
			}
			if u.Can("view", key) && recent[key] == nil {
				recent[key] = []history.CatalogRun{}
				keys = append(keys, key)
			}
		}
		rows, err := a.c.store.CatalogRecent(r.Context(), keys)
		if err == nil {
			service.ProjectLive(rows)
			for _, row := range rows {
				key := row.Project + "/" + row.Pipeline
				recent[key] = append(recent[key], history.CatalogRun{
					ID: row.ID, StartedAt: row.StartedAt, EndedAt: row.EndedAt, Status: row.Status,
					WakeAt: row.WakeAt, Execution: row.Execution,
				})
			}
		}
		catalogHistoryResponse(w, r, recent, err)
	})
	mux.HandleFunc("GET "+pipelinePath+"/forecast", a.c.pipelineForecast)
	mux.HandleFunc("GET "+pipelinePath+"/stats", func(w http.ResponseWriter, r *http.Request) {
		if !permittedPipeline(w, r, "view") {
			return
		}
		stats, err := a.c.store.CatalogStats(r.Context(), r.PathValue("project"), r.PathValue("pipeline"))
		catalogHistoryResponse(w, r, stats, err)
	})
	mux.HandleFunc("GET "+pipelinePath, func(w http.ResponseWriter, r *http.Request) {
		if !permittedPipeline(w, r, "view") {
			return
		}
		revisions, err := a.store.Revisions(r.Context(), r.PathValue("project"), r.PathValue("pipeline"))
		catalogResponse(w, 200, revisions, err)
	})
	mux.HandleFunc("POST "+pipelinePath+"/run", func(w http.ResponseWriter, r *http.Request) {
		a.run(w, r, admin)
	})
	mux.Handle("POST /api/cancel", view)
	mux.HandleFunc("POST /api/resume", func(w http.ResponseWriter, r *http.Request) {
		u := principal(r)
		if u.Name == access.Runner {
			http.Error(w, "method not allowed", 405)
			return
		}
		var req struct {
			ID      string `json:"id"`
			Version int    `json:"version"`
		}
		err := decodeBody(w, r, 4096, &req)
		if err == nil && !a.c.canRunAction(r.Context(), u, req.ID, "operate") {
			err = access.ErrDenied
		}
		if err == nil {
			err = a.c.resumeInterrupted(r.Context(), req.ID, req.Version)
		}
		catalogResponse(w, http.StatusAccepted, true, err)
	})
	mux.HandleFunc("GET "+pipelinePath+"/parameters", func(w http.ResponseWriter, r *http.Request) {
		if !admin {
			http.NotFound(w, r)
			return
		}
		params, err := a.store.Parameters(r.Context(), r.PathValue("project"), r.PathValue("pipeline"), r.URL.Query().Get("run"))
		catalogResponse(w, 200, params, err)
	})
	mux.HandleFunc("GET "+pipelinePath+"/sources", func(w http.ResponseWriter, r *http.Request) {
		if !permittedPipeline(w, r, "publish") {
			return
		}
		files, err := a.store.Sources(r.Context(), r.PathValue("project"), r.PathValue("pipeline"), r.URL.Query().Get("revision"))
		catalogResponse(w, 200, files, err)
	})
	mux.HandleFunc("POST "+pipelinePath+"/settings", a.settings)
	mux.HandleFunc("POST /api/publish", a.publish)
	return mux
}

func (a *catalogAPI) publish(w http.ResponseWriter, r *http.Request) {
	u := principal(r)
	if u.Name == access.Runner {
		http.Error(w, "method not allowed", 405)
		return
	}
	var p project.Project
	if err := decodeBody(w, r, 16<<20, &p); err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	refs, err := a.publishAs(ctx, u, p)
	if err == nil {
		targets := make([]string, 0, len(refs))
		for _, k := range slices.Sorted(maps.Keys(refs)) {
			targets = append(targets, p.Name+"/"+k+" "+refs[k])
		}
		a.c.audit(u.Name, "publish", strings.Join(targets, ", "), "ok")
	}
	catalogResponse(w, 200, map[string]any{"project": p.Name, "revisions": refs}, err)
}

func (a *catalogAPI) publishAs(ctx context.Context, u access.Principal, p project.Project) (map[string]string, error) {
	// A project manifest can also reroute events and reference operator
	// credentials. Publishing individual definitions does not grant that power.
	if !u.Valid() || !u.Admin() && (p.Config != nil || len(p.Pipelines) == 0) {
		return nil, access.ErrDenied
	}
	for k := range p.Pipelines {
		scope := p.Name + "/" + k
		if !u.Can("publish", scope) || !u.Admin() && u.Binding(scope).RunAs != "" {
			return nil, access.ErrDenied
		}
	}
	publication, err := catalog.PreparePublication(ctx, p)
	if err != nil {
		return nil, err
	}
	_, release := a.c.ledger.Access.Fence()
	defer release()
	if !u.Valid() {
		return nil, access.ErrDenied
	}
	return a.store.CommitPublication(ctx, publication, "published")
}

func (a *catalogAPI) settings(w http.ResponseWriter, r *http.Request) {
	u := principal(r)
	if u.Name == access.Runner {
		http.Error(w, "method not allowed", 405)
		return
	}
	if !permittedPipeline(w, r, "maintain") {
		return
	}
	var cfg catalog.Settings
	err := decodeBody(w, r, 4096, &cfg)
	if err == nil && cfg.Priority != "" && !slices.Contains([]string{"idle", "low", "normal", "high", "critical"}, cfg.Priority) {
		err = errors.New("invalid priority")
	}
	// Check under the same access fence as the write: a queue can be
	// archived between decoding the request and acquiring the fence.
	update := func() error {
		if cfg.Queue != "" && !a.c.queueAvailable(cfg.Queue) {
			return errors.New("unknown queue")
		}
		if u.Admin() {
			return a.store.Update(r.Context(), r.PathValue("project"), r.PathValue("pipeline"), cfg)
		}
		return a.store.Maintain(r.Context(), r.PathValue("project"), r.PathValue("pipeline"), cfg)
	}
	if err == nil && u.Admin() {
		err = a.c.ledger.Access.UpdateSettings(u, pipelineScope(r), cfg.AllowRun, update)
		if err == nil {
			a.c.refreshAccess()
		}
	} else if err == nil {
		_, release := a.c.ledger.Access.Fence()
		if !u.Valid() || u.Binding(pipelineScope(r)).RunAs != "" {
			err = access.ErrDenied
		} else {
			err = update()
		}
		release()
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
	u := principal(r)
	if !permittedPipeline(w, r, "view") {
		return
	}
	if !u.Can("run", pipelineScope(r)) {
		catalogResponse(w, 0, nil, access.ErrDenied)
		return
	}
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
		if !req.Latest {
			a.repeat(w, r, rerunRequest{Source: req.From, Mode: "all", ID: req.ID}, pipelineScope(r))
			return
		}
		params, err := a.store.Parameters(ctx, name, key, req.From)
		if err != nil {
			catalogResponse(w, 0, nil, err)
			return
		}
		req.Parameters = params
		req.Revision = ""
	}
	var launch *catalog.Launch
	var err error
	if !admin && u.Name != access.Runner {
		launch, err = a.store.PrepareGranted(ctx, name, key, req.Parameters, a.c.timeout)
	} else {
		launch, err = a.store.Prepare(ctx, name, key, req.Parameters, admin, a.c.timeout)
	}
	if err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	launch.FromRun = req.From != ""
	a.accept(w, r, req.ID, launch.Program, admission{launch: launch})
}

func (a *catalogAPI) accept(w http.ResponseWriter, r *http.Request, id string, s orchestration.Snapshot, adm admission) {
	if id == "" {
		id = newRunID()
	}
	adm.caller, adm.fresh, adm.link = principal(r), true, r.Header.Get("traceparent")
	if _, err := a.c.launch(id, s, adm); err != nil {
		if !adm.caller.Admin() && errors.Is(err, catalog.ErrForbidden) {
			// Project constraints and queue lifecycle are admin-only.
			catalogResponse(w, 0, nil, catalog.ErrForbidden)
			return
		}
		if errors.Is(err, access.ErrDenied) {
			catalogResponse(w, 0, nil, err)
			return
		}
		launchError(w, err)
		return
	}
	catalogResponse(w, http.StatusAccepted, map[string]string{"id": id, "status": "accepted"}, nil)
}

func newRunID() string { return "run-" + strings.ToLower(rand.Text()[:12]) }
