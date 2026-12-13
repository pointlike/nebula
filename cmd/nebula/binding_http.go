package main

import (
	"context"
	"net/http"

	"nebula/internal/binding"
	"nebula/internal/fleet"
	"nebula/internal/secrets"
	"nebula/internal/simulation"
)

// Only copy public metadata into the coordinator. A remote-only process
// does not retain a credential resolver, provider config or provider argv.
type bindingCatalog struct {
	Providers []secrets.Info `json:"providers"`
	Bindings  []bindingView  `json:"bindings"`
}

type bindingView struct {
	binding.Capability
	Provider  string   `json:"provider,omitempty"`
	Available []string `json:"available"`
}

func catalogFor(s *secrets.Store) bindingCatalog {
	c := bindingCatalog{Providers: s.Providers()}
	for _, b := range s.Capabilities() {
		c.Bindings = append(c.Bindings, bindingView{Capability: b, Provider: s.ProviderFor(b.Name)})
	}
	return c
}

func (c *coordinator) listBindings(w http.ResponseWriter, r *http.Request) {
	agents, err := c.hub.Fleet(r.Context())
	if err != nil {
		http.Error(w, "fleet unavailable", 503)
		return
	}
	v := c.bindings
	v.Bindings = append([]bindingView{}, v.Bindings...)
	if v.Providers == nil {
		v.Providers = []secrets.Info{}
	}
	for i, b := range v.Bindings {
		v.Bindings[i].Available = fleet.BindingAgents(b.Capability, agents)
	}
	catalogResponse(w, 200, v, nil)
}

func (c *coordinator) planBinding(w http.ResponseWriter, r *http.Request) {
	var req fleet.BindingRequest
	if err := decodeBody(w, r, 1<<20, &req); err != nil || !binding.ValidName(req.Name) {
		http.Error(w, "expected a binding name and optional agent list and time window", 400)
		return
	}
	if _, ok := binding.Find(c.hub.Bindings, req.Name); !ok {
		http.Error(w, "unknown binding", 400)
		return
	}
	if req.Since == "" {
		req.Since = "24h"
	}
	var impact fleet.BindingImpact
	err := c.withFleet(r.Context(), true, req.Since, func(ctx context.Context, agents []fleet.Agent, history *simulation.Workload) error {
		var err error
		impact, err = fleet.InspectBinding(ctx, c.hub.Bindings, agents, req, history)
		return err
	})
	if !principal(r).Valid() {
		http.Error(w, "access denied", 403)
		return
	}
	catalogResponse(w, 200, impact, err)
}
