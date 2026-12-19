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
	"nebula/internal/cluster"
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

// The trusted-local transition and its grants are one policy revision.
// Evaluate the mode against the same snapshot used for authorization.
func (c *coordinator) requiresLogin(p *access.Policy) bool {
	return c.tokenAuth || p.LocalAuth()
}

// Keep expensive password work separate from pipeline capacity.
type passwordLimit chan struct{}

func (p passwordLimit) acquire(w http.ResponseWriter) bool {
	select {
	case p <- struct{}{}:
		return true
	default:
		http.Error(w, "login busy", http.StatusTooManyRequests)
		return false
	}
}

func (p passwordLimit) release() { <-p }

func (c *coordinator) loginRoutes(admin string, passwords passwordLimit) (http.Handler, error) {
	mux := http.NewServeMux()
	s := c.ledger.Access
	mux.HandleFunc("POST /auth/setup", func(w http.ResponseWriter, r *http.Request) {
		conflict := func() {
			http.Error(w, "Account setup is complete. Sign in to continue.", http.StatusConflict)
		}
		if !s.Policy().NeedsSetup() {
			conflict()
			return
		}
		var req struct{ Name, Password, Token string }
		if decodeBody(w, r, 64<<10, &req) != nil {
			http.Error(w, "invalid setup request", http.StatusBadRequest)
			return
		}
		// The first browser to arrive must not be able to claim a
		// token-protected coordinator, even when it runs on loopback.
		if c.tokenAuth {
			if !check(admin, req.Token) {
				c.audit("anonymous", "setup", "bootstrap", "denied")
				http.Error(w, "Invalid administrator token.", http.StatusForbidden)
				return
			}
		} else if !cluster.Loopback(r.RemoteAddr) || !cluster.Loopback(r.Host) {
			http.Error(w, "Local setup requires a loopback connection.", http.StatusForbidden)
			return
		}
		if !passwords.acquire(w) {
			return
		}
		defer passwords.release()
		result, err := s.Setup(r.Context(), req.Name, req.Password, !c.tokenAuth)
		if errors.Is(err, access.ErrDenied) {
			conflict()
			return
		}
		if err != nil {
			catalogResponse(w, 200, nil, err)
			return
		}
		c.refreshAccess()
		session(w, r, result)
		catalogResponse(w, http.StatusOK, true, nil)
	})
	mux.HandleFunc("POST /auth/login", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Name, Password string
			CLI            bool
		}
		if decodeBody(w, r, 64<<10, &req) != nil {
			http.Error(w, "invalid login", 400)
			return
		}
		if !passwords.acquire(w) {
			return
		}
		defer passwords.release()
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
	return http.NewCrossOriginProtection().Handler(mux), nil
}

func (c *coordinator) authenticate(r *http.Request, admin, runner, key string) (access.Principal, error) {
	s := c.ledger.Access
	if local := s.System(access.Admin); !c.requiresLogin(local.Policy) {
		return local, nil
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
		case "POST /api/rerun":
			if resp.status == http.StatusAccepted {
				return // admitted reruns already recorded a launch in the inbox transaction
			}
		case "POST /api/fleet", "POST /api/fleet/rollout", "POST /api/admin/agents", "POST /api/admin/agents/enroll",
			"POST /api/admin", "POST /api/admin/apply":
			return // recorded with the actual operation and targets
		case "POST /auth/password", "POST /api/access", "POST /api/submit", "POST " + pipelinePath + "/run", "POST /api/control", "POST /api/signal", "POST /api/publish":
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

func (c *coordinator) accessRoutes(mux *http.ServeMux, admin bool, passwords passwordLimit) {
	s := c.ledger.Access
	mux.HandleFunc("GET /api/me", func(w http.ResponseWriter, r *http.Request) {
		u := principal(r)
		teams, grants := u.Effective(u.Name)
		me := map[string]any{
			"name": u.Name, "admin": u.Admin(), "teams": teams, "grants": grants,
			"session": u.Token.Session, "expires": u.Token.Expires,
			"managed": c.requiresLogin(u.Policy), "hasPassword": u.HasPassword(u.Name),
			"oidc": c.cfg.OIDC != nil, "tokenAuth": c.tokenAuth,
		}
		if u.Token.Session {
			me["sessionID"] = u.Token.ID
		}
		catalogResponse(w, 200, me, nil)
	})
	mux.HandleFunc("POST /auth/password", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ Current, Password string }
		if decodeBody(w, r, 64<<10, &req) != nil || req.Password == "" {
			http.Error(w, "Expected the current and new password.", http.StatusBadRequest)
			return
		}
		if !passwords.acquire(w) {
			return
		}
		defer passwords.release()
		if err := s.ChangePassword(r.Context(), principal(r), req.Current, req.Password); err != nil {
			if errors.Is(err, access.ErrDenied) {
				http.Error(w, "Check your current password and session.", http.StatusForbidden)
				return
			}
			catalogResponse(w, 200, nil, err)
			return
		}
		session(w, r, access.Issued{})
		catalogResponse(w, 200, true, nil)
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
		if !c.requiresLogin(principal(r).Policy) {
			http.Error(w, "enable sign-in to manage access", 403)
			return
		}
		if err := decodeBody(w, r, 64<<10, &req); err != nil {
			http.Error(w, "invalid access request", 400)
			return
		}
		if admin && (req.Op == "create" || req.Op == "password") && req.Password != "" {
			if !passwords.acquire(w) {
				return
			}
			defer passwords.release()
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
	mux.HandleFunc("GET /api/explain", c.explain)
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
		f := access.AuditFilter{
			Query: q.Get("q"), Actor: q.Get("actor"), Action: q.Get("action"),
			Target: q.Get("target"), Result: q.Get("result"),
		}
		for key, dst := range map[string]*int64{"before": &f.Before, "from": &f.From, "to": &f.To} {
			if !q.Has(key) {
				continue
			}
			n, err := strconv.ParseInt(q.Get(key), 10, 64)
			if err != nil || n < 0 || key != "from" && n == 0 {
				http.Error(w, "invalid audit "+key, http.StatusBadRequest)
				return
			}
			*dst = n
		}
		if f.To > 0 && f.From >= f.To {
			http.Error(w, "invalid audit time range", http.StatusBadRequest)
			return
		}
		rows, err := s.Events(r.Context(), f)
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
		catalogResponse(w, 200, nil, err)
		return
	}
	who := u.ForLaunch(name, scope, revision)
	teams, grants := u.Effective(name)
	eligible := []string{}
	agentPools := map[string]string{}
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
				agentPools[agent.ID] = agent.Pool
			}
		}
		if len(eligible) == 0 {
			reason = "No permitted agents"
		}
	}
	// Return provenance from the same policy snapshot as the decision. An
	// administrator may have changed the binding since the directory loaded.
	limits := []access.Boundary{}
	for _, id := range []string{project, scope} {
		if b := u.Binding(id); b.Scope != "" {
			limits = append(limits, b)
		}
	}
	var delegated []access.Grant
	if who.RunAs != name {
		_, assigned := u.Effective(who.RunAs)
		for _, g := range assigned {
			if g.Role == "admin" || g.Role == "use" && (strings.HasPrefix(g.Scope, "agent:") || strings.HasPrefix(g.Scope, "pool:")) {
				delegated = append(delegated, g)
			}
		}
	}
	catalogResponse(w, 200, map[string]any{
		"agentPools": agentPools, "limits": limits, "delegatedGrants": delegated,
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
	named := c.registry().byID
	for id, g := range named {
		if g.Source == "revoked" {
			continue
		}
		byID[id] = agentView{ID: id, Pool: g.Pool, Disabled: g.Disabled}
	}
	for _, a := range c.scheduler.Agents() {
		g, ok := named[a.ID]
		if ok && g.Pool != a.Pool {
			continue
		}
		byID[a.ID] = agentView{ID: a.ID, Pool: a.Pool, Disabled: g.Disabled, Online: true,
			Draining: g.Disabled || a.Draining, Capacity: &a.Capacity, Used: &a.Used}
	}
	out := []agentView{}
	for _, id := range slices.Sorted(maps.Keys(byID)) {
		a := byID[id]
		if !u.Agent(u.Name, "view", id, a.Pool) {
			continue
		}
		_, registered := named[id]
		a.CanUse = !a.Disabled && u.Agent(u.Name, "use", id, a.Pool) && (registered || u.Admin())
		a.CanManage = u.Agent(u.Name, "manage", id, a.Pool)
		out = append(out, a)
	}
	return out
}

// Both roles have the same run-only API. The restricted /api/cluster?run=
// route also comes here for older clients.
func (c *coordinator) explain(w http.ResponseWriter, r *http.Request) {
	u := principal(r)
	id := r.URL.Query().Get("run")
	if id == "" || len(id) > 256 || !c.canRunAction(r.Context(), u, id, "view") {
		http.NotFound(w, r)
		return
	}
	// Ready is journaled before enqueue. Read live work first, then join
	// invocation names by ID. A terminal record wins over a stale offer.
	c.mu.Lock()
	var live string
	if run := c.live[id]; run != nil {
		live = run.Status
	}
	c.mu.Unlock()
	var snap scheduler.Snapshot
	if live == "running" {
		snap = c.scheduler.Inspect(id, explainLimit)
	}
	d, err := c.runService().Inspect(r.Context(), id, false)
	if errors.Is(err, runs.ErrNotFound) {
		if live == "" {
			http.NotFound(w, r)
			return
		}
		d.Status = live // accepted, possibly queued behind a run group
	} else if err != nil {
		http.Error(w, "run history unavailable", http.StatusServiceUnavailable)
		return
	} else if d.Status == "interrupted" && live != "" {
		d.Status = live // an expired heartbeat is only a display hint
	}
	if d.Phase == "" && (d.Status == "running" || d.Status == "queued") {
		d.Execution = c.execution([]string{id})[id]
	}
	report := c.explainRun(u, id, d, snap)
	if len(d.Nodes) > 0 && (d.Status == "running" || d.Status == "waiting") {
		c.explainForecast(r.Context(), u, &report, &d)
	}
	if !u.Valid() {
		http.NotFound(w, r)
		return
	}
	catalogResponse(w, 200, report, nil)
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
