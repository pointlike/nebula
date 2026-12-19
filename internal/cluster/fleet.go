package cluster

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"nebula/internal/binding"
	"nebula/internal/extension"
	"nebula/internal/fleet"
	"nebula/internal/release"
	"nebula/internal/scheduler"
)

// Bound the retained advertisement independently of the much larger
// command frame limit. Only effective handlers and pool reach inventory.
func boundedAgent(a scheduler.Agent) bool {
	if len(a.ID) > 256 || len(a.OS) > 128 || len(a.Arch) > 128 || len(a.Labels) > 256 || len(a.Handlers) > 256 {
		return false
	}
	for _, label := range a.Labels {
		if len(label) > 256 {
			return false
		}
	}
	return true
}

// Capabilities are independent of build version, registration, and load.
func fingerprint(a scheduler.Agent, installed ...extension.Descriptor) string {
	a.ID = ""
	a.Labels = slices.Compact(slices.Sorted(slices.Values(a.Labels)))
	a.Handlers = slices.Compact(slices.Sorted(slices.Values(a.Handlers)))
	// Bundle, binding and handler lists are canonical at registration. Omitting
	// an empty list preserves fingerprints from existing rollout plans.
	data, _ := json.Marshal(struct {
		scheduler.Agent
		Extensions []extension.Descriptor `json:"extensions,omitempty"`
	}{a, installed})
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func addEvent(a *fleet.Agent, kind, reason string) {
	at := time.Now().UnixMicro()
	if n := len(a.Events); n > 0 {
		at = max(at, a.Events[n-1].At+1)
	}
	a.Events = append(a.Events[max(0, len(a.Events)-11):], fleet.Event{At: at, Kind: kind, Reason: reason})
}

// A rapid reconnect may commit before the preceding disconnect. Never
// overwrite the newer registration. Holds live separately in the ledger;
// no session, token, transport error or work description is stored here.
func (l *Ledger) saveAgent(ctx context.Context, a fleet.Agent) error {
	data, err := json.Marshal(a)
	if err != nil {
		return err
	}
	_, err = l.db.ExecContext(ctx, `INSERT INTO fleet_agents(name,changed,info) VALUES(?,?,?)
		ON CONFLICT(name) DO UPDATE SET changed=excluded.changed,info=excluded.info
		WHERE fleet_agents.changed<excluded.changed`, a.ID, a.Events[len(a.Events)-1].At, data)
	return err
}

func (h *Hub) restoreFleet(ctx context.Context) error {
	rows, err := h.Ledger.readers.QueryContext(ctx, `SELECT name,info FROM fleet_agents`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var data []byte
		if err := rows.Scan(&id, &data); err != nil {
			return err
		}
		var a fleet.Agent
		if err := json.Unmarshal(data, &a); err != nil || id == "" || a.ID != id || id == "local" || !boundedAgent(a.Agent) || len(a.Events) > 12 ||
			extension.ValidateDescriptors(a.Extensions) != nil || binding.ValidateCapabilities(a.Bindings) != nil || len(a.Bindings) > 0 && a.Protocol < 6 ||
			(len(a.Extensions) > 0 || len(a.Bindings) > 0) && a.Fingerprint != fingerprint(a.Agent, a.Extensions...) {
			return errors.New("invalid agent inventory record")
		}
		if a.Connected {
			a.Connected, a.Healthy, a.Problem = false, false, "coordinator restarted"
			addEvent(&a, "disconnected", a.Problem)
		}
		h.records[id] = &a
	}
	return rows.Err()
}

func healthProblem(a *fleet.Agent, now int64) string {
	if now-a.LastSeen >= (3*heartbeat).Microseconds() || a.LastSeen > now {
		return staleProblem
	}
	if a.CertExpires > 0 && a.CertExpires <= now {
		return certProblem
	}
	return a.Problem
}

func updateHealth(a *fleet.Agent, sample *agentHealth) {
	a.LastSeen = time.Now().UnixMicro()
	if sample == nil {
		// v5 reports transport liveness only.
		sample = &agentHealth{Ready: true}
		if a.Protocol > protocol {
			sample = &agentHealth{Problem: invalidProblem}
		}
	}
	a.Healthy, a.Problem = sample.Ready, sample.Problem
	a.CertExpires, a.Receipts = sample.CertExpires, sample.Receipts
	if problem := healthProblem(a, a.LastSeen); problem != "" {
		a.Healthy, a.Problem = false, problem
	}
}

// Persist the effective registration before publishing any capacity.
func (h *Hub) registration(ctx context.Context, old *fleet.Agent, a fleet.Agent, build *release.Manifest, health *agentHealth) (*fleet.Agent, error) {
	a.Version, a.Connected = "legacy/unknown", true
	if build != nil {
		a.Version, a.Build = build.Version, build
	}
	updateHealth(&a, health)
	a.Since = a.LastSeen
	if old != nil {
		a.Events = old.Events
		if old.Fingerprint != a.Fingerprint {
			addEvent(&a, "changed", "capabilities changed")
		}
		if old.Version != a.Version || old.Protocol != a.Protocol || build != nil && !old.Matches(*build) {
			addEvent(&a, "changed", "build or protocol changed")
		}
	}
	addEvent(&a, "connected", a.Problem)
	return &a, h.Ledger.saveAgent(ctx, a)
}

// Heartbeats normally update just memory. Persist health transitions, never
// a receipt count or liveness tick alone.
func (h *Hub) reportHealth(ctx context.Context, p *peer, sample *agentHealth) error {
	h.mu.Lock()
	a := h.records[p.id]
	problem := healthProblem(a, time.Now().UnixMicro())
	updateHealth(a, sample)
	p.unchecked = false
	if a.Problem == problem {
		h.mu.Unlock()
		return nil
	}
	kind := "unhealthy"
	if a.Healthy {
		kind = "healthy"
	}
	addEvent(a, kind, a.Problem)
	h.applyGate(p.id)
	changed := *a
	h.mu.Unlock()
	return h.Ledger.saveAgent(ctx, changed)
}

// Do not make an idle, deliberately isolated agent wait out a full lease
// after a planned restart. A new process cannot inherit the old session.
func (h *Hub) replaceable(p *peer) bool {
	g := h.holds[p.id]
	return p.conn == nil && p.disconnected != nil && p.registered && (g.maintenance || g.quarantine || g.manual) && h.idle(p.id)
}

func (h *Hub) idle(id string) bool {
	p := h.peers[id]
	// A handshake isn't offline: its previous session can still resume.
	if p != nil && (p.retiring || !p.ready && p.disconnected == nil ||
		len(p.pending) != 0 || p.adopted != 0 || len(p.draining) != 0 || p.unchecked) {
		return false
	}
	if a := h.records[id]; a != nil && a.Receipts != 0 {
		return false
	}
	for _, m := range h.missing {
		if m.agent == id {
			return false
		}
	}
	for _, owner := range h.owners {
		if owner.id == id {
			return false
		}
	}
	for _, a := range h.Scheduler.Agents() {
		if a.ID == id {
			return a.Draining && a.Running == 0 && a.Pins == 0
		}
	}
	return p == nil || !p.registered
}

// Fleet snapshots the in-memory index and registered capacity in one pass.
// It never loads a journal, enumerates queued work, or queries per-agent.
func (h *Hub) Fleet(ctx context.Context) ([]fleet.Agent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !h.current() {
		return nil, errors.New("coordinator unavailable")
	}
	h.mu.Lock()
	agents := h.fleetLocked()
	h.mu.Unlock()
	slices.SortFunc(agents, func(a, b fleet.Agent) int { return cmp.Compare(a.ID, b.ID) })
	return agents, nil
}

func (h *Hub) fleetLocked() []fleet.Agent {
	live := h.Scheduler.Agents()
	n := max(len(h.records)+1, len(live))
	agents := make([]fleet.Agent, 0, n)
	index := make(map[string]int, n)
	ensure := func(id string) *fleet.Agent {
		if i, ok := index[id]; ok {
			return &agents[i]
		}
		index[id] = len(agents)
		var a fleet.Agent
		if rec := h.records[id]; rec != nil {
			a = *rec
			a.Extensions = cloneExtensions(a.Extensions)
			a.Events = slices.Clone(a.Events)
			if rec.Build != nil {
				build := *rec.Build
				a.Build = &build
			}
		}
		a.ID = id
		agents = append(agents, a)
		return &agents[len(agents)-1]
	}
	now := time.Now().UnixMicro()
	for _, s := range live {
		a := ensure(s.ID)
		a.AgentState = s
		if s.ID == "local" {
			build := release.Current()
			a.Extensions = h.localExtensions(s.Handlers)
			a.Version, a.Build, a.Protocol, a.Fingerprint = build.Version, &build, build.MaxProtocol, fingerprint(s.Agent, a.Extensions...)
			a.Connected, a.Healthy, a.LastSeen, a.Since = true, true, now, h.started
		}
	}
	for id := range h.records {
		if _, ok := index[id]; !ok {
			a := ensure(id)
			a.Labels, a.Handlers = slices.Clone(a.Labels), slices.Clone(a.Handlers)
			a.Bindings = slices.Clone(a.Bindings)
		}
	}
	for id, g := range h.holds {
		a := ensure(id)
		a.ManualDrain, a.Maintenance, a.Quarantined = g.manual, g.maintenance, g.quarantine
		a.Draining = true
	}
	for id, m := range h.missing {
		a := ensure(m.agent)
		if len(a.Blockers) == 0 {
			a.Blockers = append(a.Blockers, "unresolved recovery")
		}
		if p := h.peers[m.agent]; p == nil || p.pending[id] == nil {
			a.Pending++
		}
	}
	for i := range agents {
		a := &agents[i]
		p := h.peers[a.ID]
		// The last advertisement can predate an offline pool move.
		if h.Registration != nil {
			if pool, disabled := h.Registration(a.ID); pool != "" {
				a.Pool = pool
				a.Draining = a.Draining || disabled
			}
		}
		if p != nil {
			a.Connected = p.ready && p.conn != nil && p.conn.ctx.Err() == nil
			a.Pending += len(p.pending) + len(p.draining)
			if p.unchecked {
				a.Blockers = append(a.Blockers, "awaiting receipt verification")
			}
		}
		describeAgent(a, now)
	}
	return agents
}

func describeAgent(a *fleet.Agent, now int64) {
	if !a.Connected {
		a.Healthy, a.Running, a.Used = false, 0, scheduler.Resources{}
		a.Blockers = append(a.Blockers, "agent offline")
	} else {
		if problem := healthProblem(a, now); problem != "" {
			a.Healthy, a.Problem = false, problem
		}
		if !a.Healthy {
			a.Blockers = append(a.Blockers, cmp.Or(a.Problem, "agent unhealthy"))
		}
	}
	if a.Running > 0 {
		a.Blockers = append(a.Blockers, "active attempts")
	}
	if a.Pins > 0 {
		a.Blockers = append(a.Blockers, "pinned workspaces")
	}
	if a.Pending > 0 {
		a.Blockers = append(a.Blockers, "pending assignments")
	}
	if a.Receipts > 0 {
		a.Blockers = append(a.Blockers, "unacknowledged receipts")
	}
	switch {
	case !a.Connected:
		a.State = "offline"
	case a.Quarantined:
		a.State = "quarantined"
	case !a.Healthy:
		a.State = "unhealthy"
	case a.Maintenance && len(a.Blockers) == 0:
		a.State = "maintenance"
	case a.Maintenance && a.Running == 0 && a.Pins == 0 && a.Pending == 0:
		a.State = "verifying"
	case a.Draining:
		a.State = "draining"
	default:
		a.State = "available"
	}
}
