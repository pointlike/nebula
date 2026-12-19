package main

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"nebula/internal/access"
	"nebula/internal/catalog"
	"nebula/internal/engine"
	"nebula/internal/maintenance"
	"nebula/internal/orchestration"
	"nebula/internal/runs"
)

// Root, revision, inputs and execution settings are never request fields.
type rerunRequest struct {
	Source string      `json:"source"`
	Mode   string      `json:"mode"`
	Steps  []engine.ID `json:"steps,omitempty"`
	Only   bool        `json:"only,omitempty"`
	DryRun bool        `json:"dryRun,omitempty"`
	ID     string      `json:"id,omitempty"`
}

func (a *catalogAPI) rerun(w http.ResponseWriter, r *http.Request) {
	var req rerunRequest
	if err := decodeBody(w, r, 2<<20, &req); err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	a.repeat(w, r, req, "")
}

// The catalog's "from" route also comes here, with an explicit scope that
// must match the source. It cannot be used to launch a different pipeline.
func (a *catalogAPI) repeat(w http.ResponseWriter, r *http.Request, req rerunRequest, scope string) {
	ctx, u := r.Context(), principal(r)
	if !u.Valid() || !u.Admin() {
		catalogResponse(w, 0, nil, access.ErrDenied)
		return
	}
	if !engine.ValidSignalText(req.Source) || engine.IsChildID(req.Source) ||
		req.ID != "" && (!engine.ValidSignalText(req.ID) || engine.IsChildID(req.ID)) {
		catalogResponse(w, 0, nil, errors.New("rerun requires root run IDs"))
		return
	}
	if req.Mode != "selected" && (req.Only || len(req.Steps) != 0) {
		catalogResponse(w, 0, nil, errors.New("steps and only require selected mode"))
		return
	}
	source, err := a.c.ledger.Access.Run(ctx, req.Source)
	if err == nil && scope != "" && source.Scope != scope {
		err = sql.ErrNoRows
	}
	// A rerun is a new launch by this caller, including any current
	// service-account pin. Admission checks again under the policy fence.
	if err == nil && !u.Executable(u.ForLaunch(u.Name, source.Scope, source.Revision)) {
		err = access.ErrDenied
	}
	if err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	plan, start, err := a.c.rerunPlan(ctx, engine.Rerun{
		Source: req.Source, Mode: req.Mode, Steps: req.Steps, Only: req.Only,
	})
	if err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	s, launch, err := a.rerunProgram(ctx, source, req.Source, start.ResumeData)
	var diagnostic *engine.RunPolicy
	// Older raw submissions could record authored selectors separately,
	// at the first VM turn. Check them against current policy on every
	// kind of rerun, including ones that will not execute the original VM.
	legacy := launch == nil && (s.Queue == "" || s.Priority == "")
	if err == nil && (plan.Only || legacy) {
		var saved *engine.RunPolicy
		saved, err = a.c.ledger.RunPolicy(ctx, req.Source)
		if err == nil && legacy {
			s.Queue = cmp.Or(s.Queue, saved.Queue, "default")
			s.Priority = cmp.Or(s.Priority, saved.Priority, "normal")
		}
		if plan.Only {
			diagnostic = saved
		}
	}
	if err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	// Compile from the retained bundle without evaluating user code. Refuse
	// changed inputs, compiler output or host grants before creating a run.
	p, err := a.c.compile(s)
	if err == nil && p.Fingerprint(json.RawMessage(s.Input), 0, a.c.profile.Definition) != start.Definition {
		err = errors.New("rerun source definition, inputs or host profile changed")
	}
	if !u.Valid() {
		err = access.ErrDenied
	}
	if err == nil && req.DryRun {
		who := u.ForLaunch(u.Name, source.Scope, source.Revision)
		_, cfg := a.c.resolveAdmission(s, admission{launch: launch, rerun: &plan.Rerun, diagnostic: diagnostic}, who, u.Policy)
		if cfg.Blocked != "" {
			launchError(w, errors.New(cfg.Blocked))
			return
		}
	}
	if err != nil || req.DryRun {
		catalogResponse(w, http.StatusOK, plan, err)
		return
	}
	a.accept(w, r, req.ID, s, admission{
		launch: launch, rerun: &plan.Rerun, diagnostic: diagnostic, program: p,
	})
}

// Use the very same verified start checkpoint as the planner, without
// loading the entire journal twice. Only diagnostics need command inputs.
func (c *coordinator) rerunPlan(ctx context.Context, req engine.Rerun) (*engine.RerunPlan, engine.Event, error) {
	release, err := maintenance.AcquireStore(c.artifacts)
	if err != nil {
		return nil, engine.Event{}, err
	}
	defer release()
	load := c.store.Load
	if req.Only {
		load = c.store.LoadRerun
	}
	events, err := load(ctx, req.Source)
	if err != nil {
		return nil, engine.Event{}, err
	}
	if len(events) == 0 {
		return nil, engine.Event{}, runs.ErrNotFound
	}
	plan, err := engine.PlanRerun(ctx, req, events, c.profile.Verify)
	return plan, events[0], err
}

func (a *catalogAPI) rerunProgram(ctx context.Context, source access.Run, id string, data []byte) (orchestration.Snapshot, *catalog.Launch, error) {
	var s orchestration.Snapshot
	if source.Scope == "" {
		if source.Origin != "submission" || json.Unmarshal(data, &s) != nil || s.ChildDepth != 0 {
			return s, nil, errors.New("source has no retained coordinator submission")
		}
		return s, nil, nil
	}
	project, key, _ := strings.Cut(source.Scope, "/")
	params, err := a.store.Parameters(ctx, project, key, id)
	if err != nil {
		return s, nil, err
	}
	if params.Revision == "" || params.Revision != source.Revision || len(params.Input) == 0 {
		return s, nil, errors.New("invalid recorded launch parameters")
	}
	launch, err := a.store.Prepare(ctx, project, key, params, true, a.c.timeout)
	if err != nil {
		return s, nil, err
	}
	return launch.Program, launch, nil
}
