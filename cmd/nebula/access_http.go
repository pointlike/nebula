package main

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"nebula/internal/access"
	"nebula/internal/dashboard"
	"nebula/internal/maintenance"
	"nebula/internal/oidclogin"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

type principalKey struct{}

func principal(r *http.Request) access.Principal {
	return r.Context().Value(principalKey{}).(access.Principal)
}

func check(expected, got string) bool {
	return expected != "" && subtle.ConstantTimeCompare([]byte(expected), []byte(got)) == 1
}

const sessionCookie = "nebula_session"

func session(w http.ResponseWriter, r *http.Request, result access.Issued) {
	age := -1
	if result.Secret != "" {
		age = int(time.Until(time.UnixMicro(result.Token.Expires)).Seconds())
	}
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: result.Secret, Path: "/", HttpOnly: true, Secure: r.TLS != nil, SameSite: http.SameSiteLaxMode, MaxAge: age})
}

func (c *coordinator) loginRoutes() (http.Handler, error) {
	mux := http.NewServeMux()
	s := c.ledger.Access
	// Bound password verification independently of execution capacity.
	verifying := make(chan struct{}, 2)
	mux.HandleFunc("POST /auth/login", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name, Password string
			CLI            bool
		}
		if decodeBody(w, r, 64<<10, &req) != nil {
			http.Error(w, "invalid login", 400)
			return
		}
		select {
		case verifying <- struct{}{}:
			defer func() { <-verifying }()
		default:
			http.Error(w, "login busy", 429)
			return
		}
		result, err := s.Login(r.Context(), req.Name, req.Password, req.CLI)
		if err != nil {
			c.audit("anonymous", "login", "password", "denied")
			http.Error(w, "invalid credentials", 401)
			return
		}
		if req.CLI {
			catalogResponse(w, 200, result, nil)
			return
		}
		session(w, r, result)
		catalogResponse(w, 200, true, nil)
	})
	if cfg := c.cfg.OIDC; cfg != nil {
		oidc, err := oidclogin.New(c.ctx, *cfg, func(w http.ResponseWriter, r *http.Request, issuer, sub string) error {
			result, err := s.External(r.Context(), issuer, sub)
			if err != nil {
				c.audit("anonymous", "login", "oidc", "denied")
				return access.ErrDenied
			}
			session(w, r, result)
			return nil
		})
		if err != nil {
			return nil, err
		}
		mux.Handle("/auth/oidc/", oidc)
	}
	return mux, nil
}

func (c *coordinator) authenticate(r *http.Request, admin, runner, key string) (access.Principal, error) {
	s := c.ledger.Access
	if !c.managed {
		return s.System(access.Admin), nil
	}
	if r.Header.Get("Authorization") != "" {
		_, pw, _ := r.BasicAuth()
		switch {
		case check(admin, key) || check(admin, pw):
			return s.System(access.Admin), nil
		case check(runner, key) || check(runner, pw):
			return s.System(access.Runner), nil
		}
		return s.Authenticate(r.Context(), key, false)
	}
	if cookie, err := r.Cookie(sessionCookie); err == nil {
		return s.Authenticate(r.Context(), cookie.Value, true)
	}
	return access.Principal{}, access.ErrDenied
}

func (c *coordinator) audit(actor, action, target, result string) {
	if err := c.ledger.Access.Audit(c.ctx, actor, action, target, result); err != nil {
		fmt.Fprintln(c.logs, "audit:", err)
	}
}

func (c *coordinator) serveAs(w http.ResponseWriter, r *http.Request, u access.Principal, target http.Handler) {
	ctx := context.WithValue(r.Context(), principalKey{}, u)
	a := &dashboard.Access{All: u.Admin(), Valid: u.Valid}
	a.Projects, a.Pipelines = u.Visible(u.Name)
	a.Check = func(ctx context.Context, id string) (dashboard.RunAccess, error) { return c.runAccess(ctx, u, id) }
	r = r.WithContext(dashboard.WithAccess(ctx, a))
	if r.Method != "POST" {
		target.ServeHTTP(w, r)
		return
	}
	resp := &measuredResponse{ResponseWriter: w}
	target.ServeHTTP(resp, r)
	// Use the matched route, never an arbitrary query, body or credential.
	if resp.status < 400 {
		switch r.Pattern {
		case "POST /api/fleet", "POST /api/fleet/rollout":
			return // recorded with the actual operation and targets
		case "POST /api/access", "POST /api/submit", "POST " + pipelinePath + "/run", "POST /api/control", "POST /api/signal", "POST /api/publish":
			return // already recorded with the actual operation and target
		}
	}
	action, resource := r.Pattern, r.URL.Path
	if resource == "/api/cancel" {
		action, resource = "cancel", r.URL.Query().Get("id")
	}
	if action == "" {
		action, resource = "POST", "unknown route"
	}
	c.audit(u.Name, action, resource, strconv.Itoa(resp.status))
}

func (c *coordinator) runAccess(ctx context.Context, u access.Principal, id string) (dashboard.RunAccess, error) {
	r, err := c.ledger.Access.Run(ctx, id)
	if errors.Is(err, sql.ErrNoRows) && u.Admin() {
		err = nil
	} // standalone history
	if err != nil || !u.Valid() || !u.Admin() && (r.Scope == "" || !u.Can("view", r.Scope)) {
		return dashboard.RunAccess{}, runs.ErrNotFound
	}
	op := u.Admin() || u.Can("operate", r.Scope)
	return dashboard.RunAccess{Actor: r.Actor, Origin: r.Origin, RunAs: r.RunAs, CanCancel: op, CanResume: op && r.Actor != "",
		CanReadLogs: u.Admin() || u.Can("logs", r.Scope), CanReadPreviews: u.Admin() || u.Can("previews", r.Scope),
		CanReadArtifacts: c.artifacts != "" && (u.Admin() || u.Can("artifacts", r.Scope))}, nil
}

func (c *coordinator) canRunAction(ctx context.Context, u access.Principal, id, action string) bool {
	if !u.Valid() {
		return false
	}
	if u.Admin() {
		return true
	}
	r, err := c.ledger.Access.Run(ctx, id)
	return err == nil && r.Scope != "" && u.Can(action, r.Scope)
}

func (c *coordinator) accessRoutes(mux *http.ServeMux, admin bool) {
	s := c.ledger.Access
	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		u := principal(r)
		teams, grants := u.Effective(u.Name)
		catalogResponse(w, 200, map[string]any{"name": u.Name, "admin": u.Admin(), "teams": teams, "grants": grants, "session": u.Token.Session, "managed": c.managed}, nil)
	})
	mux.HandleFunc("POST /auth/logout", func(w http.ResponseWriter, r *http.Request) {
		u := principal(r)
		var err error
		if u.Token.ID != "" {
			_, err = s.Apply(r.Context(), u, access.Change{Op: "revoke-token", ID: u.Token.ID})
		}
		session(w, r, access.Issued{})
		catalogResponse(w, 200, true, err)
	})
	mux.HandleFunc("GET /api/tokens", func(w http.ResponseWriter, r *http.Request) {
		tokens, err := s.Tokens(r.Context(), principal(r).Name)
		catalogResponse(w, 200, tokens, err)
	})
	mux.HandleFunc("POST /api/access", func(w http.ResponseWriter, r *http.Request) {
		var req access.Change
		if !c.managed {
			http.Error(w, "set NEBULA_TOKEN to enable access management", 403)
			return
		}
		if err := decodeBody(w, r, 64<<10, &req); err != nil {
			http.Error(w, "invalid access request", 400)
			return
		}
		result, err := s.Apply(r.Context(), principal(r), req)
		if err == nil && req.Op != "issue" && req.Op != "revoke-token" && req.Op != "password" {
			c.refreshAccess()
		}
		catalogResponse(w, 200, result, err)
	})
	mux.HandleFunc("GET /api/agents", func(w http.ResponseWriter, r *http.Request) {
		catalogResponse(w, 200, c.agentViews(principal(r)), nil)
	})
	mux.HandleFunc("GET /api/run-artifact", c.runArtifact)
	if !admin {
		return
	}
	mux.HandleFunc("GET /api/access/effective", c.effective)
	mux.HandleFunc("GET /api/access", func(w http.ResponseWriter, r *http.Request) {
		state, err := s.State(r.Context())
		data := struct {
			access.State
			Agents []agentView `json:"agents"`
		}{state, c.agentViews(principal(r))}
		catalogResponse(w, 200, data, err)
	})
	mux.HandleFunc("GET /api/audit", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		before, _ := strconv.ParseInt(q.Get("before"), 10, 64)
		rows, err := s.Events(r.Context(), before, q.Get("q"))
		catalogResponse(w, 200, rows, err)
	})
}

// Show the administrator the same launch and placement checks used at
// admission. Being able to start a delegated pipeline need not confer any
// direct rights over its agents.
func (c *coordinator) effective(w http.ResponseWriter, r *http.Request) {
	u := principal(r)
	q := r.URL.Query()
	name, scope := q.Get("name"), q.Get("scope")
	project, pipeline, ok := strings.Cut(scope, "/")
	if !ok || !u.Enabled(name) || !u.Can("view", scope) {
		http.NotFound(w, r)
		return
	}
	revision, state, err := c.ledger.Catalog.Current(r.Context(), project, pipeline)
	if err != nil {
		catalogResponse(w, 0, nil, err)
		return
	}
	who := u.ForLaunch(name, scope, revision)
	teams, grants := u.Effective(name)
	eligible := []string{}
	reason := ""
	switch {
	case state != "active":
		reason = "Pipeline is " + state
	case name != access.Automation && !u.Policy.Can(name, "run", scope):
		reason = "No launch permission"
	case !u.Enabled(who.RunAs):
		reason = "Execution account disabled"
	case !u.Executable(who):
		reason = "Current revision differs from the execution binding"
	default:
		placement := c.agentScope(u.Policy, who)
		for _, agent := range c.agentViews(u) {
			if !agent.Disabled && (placement == nil || placement.Agents[agent.ID] == agent.Pool) {
				eligible = append(eligible, agent.ID)
			}
		}
		if len(eligible) == 0 {
			reason = "No permitted agents"
		}
	}
	catalogResponse(w, 200, map[string]any{
		"name": name, "scope": scope, "teams": teams, "grants": grants,
		"actions": pipelineActions(u.Policy, name, scope), "runAs": who.RunAs,
		"revision": revision, "agents": eligible, "reason": reason,
	}, nil)
}

type agentView struct {
	Disabled  bool                 `json:"disabled"`
	Capacity  *scheduler.Resources `json:"capacity,omitempty"`
	Used      *scheduler.Resources `json:"used,omitempty"`
	ID        string               `json:"id"`
	Pool      string               `json:"pool"`
	Online    bool                 `json:"online"`
	Draining  bool                 `json:"draining"`
	CanUse    bool                 `json:"canUse"`
	CanManage bool                 `json:"canManage"`
}

func (c *coordinator) agentViews(u access.Principal) []agentView {
	byID := map[string]agentView{}
	for id, g := range c.cfg.Agents {
		byID[id] = agentView{ID: id, Pool: g.Pool, Disabled: g.Disabled}
	}
	for _, a := range c.scheduler.Agents() {
		byID[a.ID] = agentView{ID: a.ID, Pool: a.Pool, Online: true, Draining: a.Draining, Capacity: &a.Capacity, Used: &a.Used}
	}
	out := []agentView{}
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		a := byID[id]
		if !u.Agent(u.Name, "view", id, a.Pool) {
			continue
		}
		a.CanUse = !a.Disabled && u.Agent(u.Name, "use", id, a.Pool) && (id == "local" || c.cfg.Agents != nil || u.Admin())
		a.CanManage = u.Agent(u.Name, "manage", id, a.Pool)
		out = append(out, a)
	}
	return out
}

// An explanation for one visible run need not disclose cluster-wide load,
// other projects' queues or an inaccessible agent's identity.
func (c *coordinator) explain(w http.ResponseWriter, r *http.Request) {
	u := principal(r)
	id := r.URL.Query().Get("run")
	if id == "" || !c.canRunAction(r.Context(), u, id, "view") {
		http.NotFound(w, r)
		return
	}
	snap := c.scheduler.Inspect(id, 100)
	type explanation struct {
		Invocation int    `json:"invocation"`
		State      string `json:"state"`
		Reason     string `json:"reason,omitempty"`
		Agent      string `json:"agent,omitempty"`
	}
	work := []explanation{}
	for _, batch := range [][]scheduler.Work{snap.Waiting, snap.Active} {
		for _, t := range batch {
			if t.Run != id {
				continue
			}
			agent := t.Agent
			if !u.Agent(u.Name, "view", agent, c.agentPool(agent)) {
				agent = ""
			}
			reason := t.Reason
			if strings.HasPrefix(reason, "collecting capacity on ") {
				reason = "collecting capacity"
			}
			work = append(work, explanation{t.Invocation, t.State, reason, agent})
		}
	}
	reason := ""
	if len(work) == 0 {
		d, err := (runs.Service{Store: c.store}).Inspect(r.Context(), id, false)
		if err == nil && d.Failure != nil && d.Failure.Kind == "agent_access" {
			reason = scheduler.ErrAccess.Error()
		}
	}
	catalogResponse(w, 200, map[string]any{"run": id, "work": work, "reason": reason}, nil)
}

// Only successful outputs of actual tree producers confer download access.
// The GC reachability index also contains caller-controlled inputs.
func (c *coordinator) runArtifact(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	id, digest := q.Get("id"), q.Get("digest")
	u := principal(r)
	if c.artifacts == "" || !c.canRunAction(r.Context(), u, id, "artifacts") {
		http.NotFound(w, r)
		return
	}
	if digest == "" {
		out, err := c.store.Exports(r.Context(), id, q.Get("after"))
		if !u.Valid() {
			http.NotFound(w, r)
			return
		}
		catalogResponse(w, 200, out, err)
		return
	}
	release, err := maintenance.AcquireStore(c.artifacts)
	if err != nil {
		http.Error(w, "artifact store unavailable", 503)
		return
	}
	defer release()
	if !c.store.HasExport(r.Context(), id, digest) || !u.Valid() {
		http.NotFound(w, r)
		return
	}
	f, err := c.objects.ArchiveContext(r.Context(), digest)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.TrimPrefix(digest, "sha256:")+`.tar"`)
	c.audit(u.Name, "download", id+" "+digest, "ok")
	io.Copy(w, f)
}
