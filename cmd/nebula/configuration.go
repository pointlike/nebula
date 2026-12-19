package main

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"nebula/internal/access"
	"nebula/internal/catalog"
	"nebula/internal/orchestration"
	"nebula/internal/project"
)

// Older clients sent the launch budget and explicit overrides, but omitted
// the definition's queue and priority. Discover those before applying system
// defaults. Never compile under the admission lock or compile the bundle twice.
func (c *coordinator) launchSubmission(ctx context.Context, b submission, a admission, captured bool) (<-chan reply, error) {
	s := b.Program
	if captured || s.Queue != "" && s.Priority != "" && s.Timeout > 0 {
		return c.launch(b.ID, s, a)
	}
	c.mu.Lock()
	if c.drained != nil || len(c.restarts) != 0 || c.runSlotsLocked() == 0 {
		defer c.mu.Unlock()
		return c.launchLocked(b.ID, s, a) // normal overload / shutdown response
	}
	if c.inspecting >= c.runSlotsLocked() {
		c.mu.Unlock()
		return nil, errCapacity
	}
	c.inspecting++
	c.mu.Unlock()

	// Compile checks for a positive turn budget. For a direct API request
	// without one, only the temporary copy gets a placeholder.
	if s.Timeout == 0 {
		s.Timeout = orchestration.DefaultTimeout
	}
	program, err := c.compile(s)
	if err == nil {
		err = b.Program.InspectSubmission(ctx, program)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inspecting--
	if err != nil {
		return nil, err
	}
	a.program = program
	return c.launchLocked(b.ID, b.Program, a)
}

// Resolve only after establishing the trusted identity. In particular, a
// child uses the parent's scope, never the name from its module declaration.
func (c *coordinator) resolveAdmission(s orchestration.Snapshot, a admission, who access.Run, policy *access.Policy) (orchestration.Snapshot, catalog.Configuration) {
	l, source := a.launch, "launch override"
	if l == nil {
		name, _, _ := strings.Cut(who.Scope, "/")
		l = catalog.Submission(s, name)
		source = "submission"
	}
	if a.parent != "" {
		source = "child request"
	} else if a.rerun != nil || l.FromRun {
		source = "recorded run"
	}
	cfg := l.Resolve(c.management(), c.timeout, source)
	cfg.Scope, cfg.Revision, cfg.Origin = who.Scope, who.Revision, who.Origin
	cfg.Identity = catalog.Setting[string]{Requested: who.Actor, Effective: who.RunAs, Source: "caller"}
	if binding := policy.Binding(who.Scope); binding.RunAs != "" {
		cfg.Identity.Source = "execution boundary"
		cfg.Identity.Constraints = []string{"pinned revision: " + binding.Revision}
	}
	if a.parent != "" {
		cfg.Identity.Source = "parent run"
	} else if who.Actor == access.Automation && who.Actor == who.RunAs {
		cfg.Identity.Source = "automation"
	}
	return l.Program, cfg
}

const configurationPath = "/api/admin/config"

func (c *coordinator) configurationRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET "+configurationPath, func(w http.ResponseWriter, r *http.Request) {
		u := principal(r)
		if !u.Valid() || !u.Admin() {
			http.NotFound(w, r)
			return
		}
		query, err := url.ParseQuery(r.URL.RawQuery)
		var cfg catalog.Configuration
		if err == nil {
			cfg, err = c.explainConfiguration(r.Context(), u, query)
		}
		if !u.Valid() {
			err = access.ErrDenied
		}
		if errors.Is(err, sql.ErrNoRows) && query.Get("run") != "" {
			http.Error(w, "no launch configuration recorded for this run", http.StatusNotFound)
			return
		}
		catalogResponse(w, 200, cfg, err)
	})
}

func (c *coordinator) explainConfiguration(ctx context.Context, u access.Principal, q url.Values) (catalog.Configuration, error) {
	var zero catalog.Configuration
	if run := q.Get("run"); run != "" && len(q) == 1 && len(q["run"]) == 1 {
		return c.ledger.Configuration(ctx, run)
	}
	params := catalog.Parameters{Revision: q.Get("revision"), Queue: q.Get("queue"), Priority: q.Get("priority")}
	name, key, _ := strings.Cut(q.Get("pipeline"), "/")
	if !project.ValidID(name) || !project.ValidID(key) {
		return zero, errors.New("expected pipeline=PROJECT/PIPELINE or run=ID")
	}
	for k, v := range q {
		if len(v) != 1 {
			return zero, errors.New("expected a single value per option")
		}
		var err error
		switch k {
		case "pipeline", "revision", "queue", "priority":
		case "jobs":
			params.Jobs, err = strconv.Atoi(v[0])
		case "timeoutMs":
			params.TimeoutMs, err = strconv.ParseInt(v[0], 10, 64)
		default:
			return zero, errors.New("unknown configuration option")
		}
		if err != nil {
			return zero, errors.New("invalid parallelism or timeout")
		}
	}
	l, err := c.ledger.Catalog.Preview(ctx, name, key, params)
	if err != nil {
		return zero, err
	}
	p, release := c.ledger.Access.Fence()
	defer release()
	who := p.ForLaunch(u.Name, l.Scope(), l.Revision())
	who.Origin = "catalog"
	_, cfg := c.resolveAdmission(l.Program, admission{launch: l}, who, p)
	if !p.Executable(who) {
		cfg.Blocked = "execution identity or revision not authorized"
	}
	return cfg, nil
}
