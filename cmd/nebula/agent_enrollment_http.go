package main

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"time"

	"nebula/internal/access"
	"nebula/internal/admin"
	"nebula/internal/cluster"
	"nebula/internal/project"
)

const (
	enrollmentPrefix = "nebula-enroll-"
	agentKeyPrefix   = "nebula-agent-"
)

func (c *coordinator) agentAdminRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/admin/agents", func(w http.ResponseWriter, r *http.Request) {
		u := principal(r)
		if !u.Valid() || !u.Admin() {
			http.Error(w, "access denied", http.StatusForbidden)
			return
		}
		agents := c.registry().byID
		out := make([]agentRegistration, 0, len(agents))
		for _, id := range slices.Sorted(maps.Keys(agents)) {
			out = append(out, agents[id])
		}
		catalogResponse(w, http.StatusOK, out, nil)
	})
	mux.HandleFunc("POST /api/admin/agents/enroll", func(w http.ResponseWriter, r *http.Request) {
		var req struct{ ID, Pool, TTL string }
		if decodeBody(w, r, 4096, &req) != nil || !project.ValidID(req.ID) || req.ID == "local" || !project.ValidID(req.Pool) {
			http.Error(w, "expected a non-local agent ID and pool", http.StatusBadRequest)
			return
		}
		ttl := 15 * time.Minute
		if req.TTL != "" {
			var err error
			ttl, err = time.ParseDuration(req.TTL)
			if err != nil || ttl < time.Microsecond || ttl > time.Hour {
				http.Error(w, "enrollment TTL must be positive and at most 1h", http.StatusBadRequest)
				return
			}
		}
		e, err := c.issueEnrollment(r.Context(), principal(r), req.ID, req.Pool, ttl)
		w.Header().Set("Cache-Control", "no-store")
		agentResponse(w, e, err)
	})
	mux.HandleFunc("POST /api/admin/agents", func(w http.ResponseWriter, r *http.Request) {
		var req agentChange
		if decodeBody(w, r, 4096, &req) != nil || !project.ValidID(req.ID) || req.Version < 1 ||
			!(req.Action == "move" && project.ValidID(req.Pool) || (req.Action == "disable" || req.Action == "enable" || req.Action == "revoke") && req.Pool == "") {
			http.Error(w, "expected an agent ID, version and disable, enable, revoke or move with a pool", http.StatusBadRequest)
			return
		}
		agentResponse(w, true, c.changeRegistration(r.Context(), principal(r), req))
	})
}

// This is the only public exchange. The invite determines the pool and
// cannot authenticate a socket. Only the worker ever sees its durable key.
func (c *coordinator) redeemEnrollment(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var req enrollmentRequest
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || !validAgentSecret(token, enrollmentPrefix) {
		http.Error(w, errInvalidEnrollment.Error(), http.StatusUnauthorized)
		return
	}
	if decodeBody(w, r, 4096, &req) != nil || req.ID == "local" || !project.ValidID(req.ID) || !validAgentHash(req.KeyHash) {
		http.Error(w, "invalid agent enrollment", http.StatusBadRequest)
		return
	}
	pool, err := c.registerAgent(r.Context(), token, req)
	agentResponse(w, map[string]string{"id": req.ID, "pool": pool}, err)
}

// Never relay storage diagnostics, which may contain credential digests.
func agentResponse(w http.ResponseWriter, result any, err error) {
	switch {
	case err == nil:
		catalogResponse(w, http.StatusOK, result, nil)
	case errors.Is(err, errInvalidEnrollment):
		http.Error(w, errInvalidEnrollment.Error(), http.StatusUnauthorized)
	case errors.Is(err, access.ErrDenied):
		http.Error(w, access.ErrDenied.Error(), http.StatusForbidden)
	case errors.Is(err, admin.ErrConflict), errors.Is(err, cluster.ErrAgentBusy):
		http.Error(w, err.Error(), http.StatusConflict)
	default:
		http.Error(w, "agent registration unavailable", http.StatusServiceUnavailable)
	}
}
