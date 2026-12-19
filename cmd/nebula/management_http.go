package main

import (
	"errors"
	"net/http"

	"nebula/internal/access"
	"nebula/internal/admin"
)

func managementResponse(w http.ResponseWriter, result any, err error) {
	if errors.Is(err, admin.ErrConflict) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	catalogResponse(w, http.StatusOK, result, err)
}

// Manual editors and manifest clients share one planner and commit path.
// A manual write supplies the version last displayed by the editor; it
// cannot claim ownership of a resource managed by a declaration.
func (c *coordinator) managementRoutes(mux *http.ServeMux) {
	const limit = 4 << 20
	mux.HandleFunc("GET /api/admin", func(w http.ResponseWriter, r *http.Request) {
		u := principal(r)
		state := c.desiredState(u.Policy)
		if !u.Valid() {
			managementResponse(w, nil, access.ErrDenied)
			return
		}
		managementResponse(w, state, nil)
	})
	mux.HandleFunc("GET /api/admin/history", func(w http.ResponseWriter, r *http.Request) {
		entries, err := admin.History(r.Context(), c.ledger.AdminReader(), r.URL.Query().Get("key"))
		if !principal(r).Valid() {
			err = access.ErrDenied
		}
		managementResponse(w, entries, err)
	})
	mux.HandleFunc("POST /api/admin/plan", func(w http.ResponseWriter, r *http.Request) {
		var req admin.Request
		if err := decodeBody(w, r, limit, &req); err != nil {
			managementResponse(w, nil, err)
			return
		}
		plan, err := c.planConfiguration(r.Context(), principal(r), req)
		managementResponse(w, plan, err)
	})
	mux.HandleFunc("POST /api/admin/apply", func(w http.ResponseWriter, r *http.Request) {
		var plan admin.Plan
		if err := decodeBody(w, r, 4*limit, &plan); err != nil {
			managementResponse(w, nil, err)
			return
		}
		state, err := c.applyConfiguration(r.Context(), principal(r), plan)
		managementResponse(w, state, err)
	})
	mux.HandleFunc("POST /api/admin", func(w http.ResponseWriter, r *http.Request) {
		var edit admin.Edit
		if err := decodeBody(w, r, limit, &edit); err != nil {
			managementResponse(w, nil, err)
			return
		}
		if edit.Version != c.management().Version {
			managementResponse(w, nil, admin.ErrConflict)
			return
		}
		u := principal(r)
		plan, err := c.planConfiguration(r.Context(), u, admin.Request{Config: edit.Config, Remove: edit.Remove})
		if err == nil && plan.Version != edit.Version {
			err = admin.ErrConflict
		}
		if err != nil {
			managementResponse(w, nil, err)
			return
		}
		state, err := c.applyConfiguration(r.Context(), u, plan)
		managementResponse(w, state, err)
	})
}
