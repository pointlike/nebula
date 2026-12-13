package main

import (
	"context"
	"net/http"

	"nebula/internal/fleet"
	"nebula/internal/simulation"
)

func (c *coordinator) listExtensions(w http.ResponseWriter, r *http.Request) {
	agents, err := c.hub.Fleet(r.Context())
	if err != nil {
		http.Error(w, "fleet unavailable", 503)
		return
	}
	catalogResponse(w, 200, fleet.Extensions(c.hub.Extensions, agents), nil)
}

func (c *coordinator) planExtension(w http.ResponseWriter, r *http.Request) {
	var req fleet.ExtensionRequest
	if err := decodeBody(w, r, 1<<20, &req); err != nil || req.Handler == "" {
		http.Error(w, "expected a handler and optional agent list and time window", 400)
		return
	}
	if req.Since == "" {
		req.Since = "24h"
	}
	var impact fleet.ExtensionImpact
	err := c.withFleet(r.Context(), true, req.Since, func(ctx context.Context, agents []fleet.Agent, history *simulation.Workload) error {
		var err error
		impact, err = fleet.InspectExtension(ctx, c.hub.Extensions, agents, req, history)
		return err
	})
	if !principal(r).Valid() {
		http.Error(w, "access denied", 403)
		return
	}
	catalogResponse(w, 200, impact, err)
}
