package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"nebula/internal/access"
	"nebula/internal/fleet"
	"nebula/internal/insights"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

// Fleet endpoints are on the instance-administrator mux. The existing
// /api/control remains available to operators with scoped drain rights.
func (c *coordinator) fleetView(w http.ResponseWriter, r *http.Request) {
	v, err := c.hub.FleetView(r.Context())
	if err != nil {
		http.Error(w, "fleet unavailable", 503)
		return
	}
	catalogResponse(w, 200, v, nil)
}

func (c *coordinator) fleetAction(w http.ResponseWriter, r *http.Request) {
	var req fleet.Action
	if err := decodeBody(w, r, 1<<20, &req); err != nil || req.Empty() {
		http.Error(w, "expected an action and explicit agent selection", 400)
		return
	}
	u := principal(r)
	ids, err := c.applyFleetAction(r.Context(), u, req)
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	c.audit(u.Name, req.Action, strings.Join(ids, ","), "ok")
	c.fleetView(w, r)
}

func (c *coordinator) applyFleetAction(ctx context.Context, u access.Principal, req fleet.Action) ([]string, error) {
	agents, err := c.hub.Fleet(ctx)
	if err != nil {
		return nil, err
	}
	selected, err := req.Targets(agents)
	if err != nil {
		return nil, err
	}
	if len(selected) == 0 {
		return nil, errors.New("no matching agents")
	}
	ids := make([]string, len(selected))
	for i, a := range selected {
		ids[i] = a.ID
	}
	_, release := c.ledger.Access.Fence()
	defer release()
	if !u.Valid() {
		return nil, access.ErrDenied
	}
	return ids, c.hub.FleetAction(ctx, req.Action, ids)
}

func (c *coordinator) fleetPlan(w http.ResponseWriter, r *http.Request) {
	var req fleet.Request
	if err := decodeBody(w, r, 1<<20, &req); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	plan, _, err := c.buildPlan(r.Context(), req)
	if !principal(r).Valid() {
		http.Error(w, "access denied", 403)
		return
	}
	catalogResponse(w, 200, plan, err)
}

func (c *coordinator) buildPlan(ctx context.Context, req fleet.Request) (fleet.Plan, []fleet.Agent, error) {
	var plan fleet.Plan
	var agents []fleet.Agent
	err := c.withFleet(ctx, req.Kind == "maintenance" || req.Since != "", req.Since, func(ctx context.Context, current []fleet.Agent, history *simulation.Workload) error {
		agents = current
		var err error
		plan, err = fleet.BuildPlan(ctx, agents, req, history)
		return err
	})
	return plan, agents, err
}

// Keep capture and replay under the same deadline and shared study budget.
func (c *coordinator) withFleet(ctx context.Context, forecast bool, since string, plan func(context.Context, []fleet.Agent, *simulation.Workload) error) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	var history *simulation.Workload
	if forecast {
		window := 24 * time.Hour
		if since != "" {
			d, err := time.ParseDuration(since)
			if err != nil || d < time.Microsecond || d > 366*24*time.Hour {
				return errors.New("choose --since between 1us and 8784h")
			}
			window = d
		}
		study := c.obs.studies
		if study == nil {
			return errors.New("coordinator analytics unavailable")
		}
		select {
		case study.busy <- struct{}{}:
			defer func() { <-study.busy }()
		default:
			return errors.New("another study is running; retry shortly")
		}
		// Replay historical demand on today's fleet, including current queue
		// policy. Avoid loading months of obsolete topology snapshots.
		end := time.Now().UnixMicro()
		q := insights.Query{From: end - window.Microseconds(), To: end}
		policy := scheduler.Config{Queues: c.cfg.Queues, MaxReady: c.cfg.MaxReady, PreemptForCritical: c.cfg.PreemptForCritical}
		_, states, paused := c.scheduler.Inventory(0)
		initial := simulation.FleetChange{AtUs: q.From, Config: policy, Paused: paused}
		for _, state := range states {
			initial.Agents = append(initial.Agents, state.Agent)
			if state.Draining {
				initial.Drained = append(initial.Drained, state.ID)
			}
		}
		var err error
		history, err = simulation.Capture(ctx, study.db, q, []simulation.FleetChange{initial}, 100000)
		if err != nil {
			return err
		}
	}
	agents, err := c.hub.Fleet(ctx)
	if err != nil {
		return err
	}
	return plan(ctx, agents, history)
}

func (c *coordinator) rollout(w http.ResponseWriter, r *http.Request) {
	var cmd fleet.Command
	if err := decodeBody(w, r, 1<<20, &cmd); err != nil {
		http.Error(w, err.Error(), 400)
		return
	}
	var plan fleet.Plan
	var selected []fleet.Agent
	if cmd.Action == "start" {
		if cmd.Kind != "upgrade" || cmd.Revision != 0 || cmd.Empty() {
			http.Error(w, "expected an upgrade and explicit agent selection", 400)
			return
		}
		var err error
		// Build from the coordinator's own inventory. Neither a client plan
		// nor a long-running forecast holds the operator lock.
		plan, selected, err = c.buildPlan(r.Context(), cmd.Request)
		if err == nil {
			selected, err = cmd.Targets(selected)
		}
		if err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
	}
	u := principal(r)
	_, release := c.ledger.Access.Fence()
	if !u.Valid() {
		release()
		http.Error(w, "access denied", 403)
		return
	}
	result, err := c.hub.ChangeRollout(r.Context(), cmd, plan, selected)
	release()
	if err != nil {
		http.Error(w, err.Error(), 409)
		return
	}
	c.audit(u.Name, "upgrade."+cmd.Action, fmt.Sprintf("%s revision %d", result.Plan.Target.Version, result.Revision), "ok")
	catalogResponse(w, 200, result, nil)
}
