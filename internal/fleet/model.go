// Package fleet defines the operational view shared by the coordinator,
// command line and rollout planner. All timestamps use Unix microseconds.
package fleet

import (
	"fmt"
	"slices"

	"nebula/internal/extension"
	"nebula/internal/release"
	"nebula/internal/scheduler"
	"nebula/internal/simulation"
)

type Event struct {
	At     int64  `json:"at"`
	Kind   string `json:"kind"`
	Reason string `json:"reason,omitempty"`
}

type Agent struct {
	scheduler.AgentState
	Extensions  []extension.Descriptor `json:"extensions,omitempty"`
	Version     string                 `json:"version"`
	Build       *release.Manifest      `json:"build,omitempty"`
	Protocol    int                    `json:"protocol"`
	Fingerprint string                 `json:"fingerprint"`
	Connected   bool                   `json:"connected"`
	Healthy     bool                   `json:"healthy"`
	LastSeen    int64                  `json:"lastSeen"`
	Since       int64                  `json:"since"`
	CertExpires int64                  `json:"certExpires,omitempty"`
	Problem     string                 `json:"problem,omitempty"`
	State       string                 `json:"state"`
	Quarantined bool                   `json:"quarantined,omitempty"`
	ManualDrain bool                   `json:"manualDrain,omitempty"`
	Pending     int                    `json:"pending"`
	Receipts    int                    `json:"receipts"`
	Blockers    []string               `json:"blockers,omitempty"`
	Events      []Event                `json:"events,omitempty"`
}

// A label alone is insufficient if two builds report different contracts.
func (a *Agent) Matches(target release.Manifest) bool {
	return a.Build != nil && *a.Build == target && a.Version == target.Version &&
		a.Protocol >= target.MinProtocol && a.Protocol <= target.MaxProtocol
}

type Selector struct {
	IDs       []string `json:"ids,omitempty"`
	Pool      string   `json:"pool,omitempty"`
	Labels    []string `json:"labels,omitempty"`
	Unhealthy bool     `json:"unhealthy,omitempty"`
}

func (s Selector) Empty() bool {
	return len(s.IDs) == 0 && s.Pool == "" && len(s.Labels) == 0 && !s.Unhealthy
}

// Targets excludes the embedded executor from implicit operations, even
// when it shares a pool with remote agents. Inventory still lists it.
func (s Selector) Targets(agents []Agent) ([]Agent, error) {
	group, err := s.Select(agents)
	if len(s.IDs) == 0 {
		group = slices.DeleteFunc(group, func(a Agent) bool { return a.ID == "local" })
	}
	return group, err
}

// Select intersects filters. An explicit identity list is an exact request:
// fail instead of silently operating on a subset when the fleet changes.
func (s Selector) Select(agents []Agent) ([]Agent, error) {
	ids, err := selectedIDs(s.IDs)
	if err != nil {
		return nil, err
	}
	for _, label := range s.Labels {
		if label == "" {
			return nil, fmt.Errorf("empty agent label")
		}
	}
	var out []Agent
	for _, a := range agents {
		if len(s.IDs) > 0 && !ids[a.ID] || s.Pool != "" && a.Pool != s.Pool || s.Unhealthy && a.Healthy {
			continue
		}
		if slices.ContainsFunc(s.Labels, func(label string) bool { return !slices.Contains(a.Labels, label) }) {
			continue
		}
		delete(ids, a.ID)
		out = append(out, a)
	}
	for _, id := range s.IDs {
		if ids[id] {
			return nil, fmt.Errorf("agent %q missing or outside selection", id)
		}
	}
	return out, nil
}

func selectedIDs(ids []string) (map[string]bool, error) {
	selected := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id == "" || selected[id] {
			return nil, fmt.Errorf("empty or duplicate agent ID %q", id)
		}
		selected[id] = true
	}
	return selected, nil
}

type Action struct {
	Selector
	Action string `json:"action"`
}

type Request struct {
	Selector
	Kind         string            `json:"kind"` // maintenance or upgrade
	Version      string            `json:"version,omitempty"`
	Target       *release.Manifest `json:"target,omitempty"`
	BatchSize    int               `json:"batchSize,omitempty"`
	Canary       int               `json:"canary,omitempty"`
	MinAvailable int               `json:"minAvailable,omitempty"`
	Since        string            `json:"since,omitempty"`
}

type Batch struct {
	IDs       []string            `json:"ids"`
	Available int                 `json:"available"`
	Projected *simulation.Metrics `json:"projected,omitempty"`
	Stalled   []string            `json:"stalled,omitempty"`
}

type Plan struct {
	Kind         string              `json:"kind"`
	Current      release.Manifest    `json:"current"`
	Target       *release.Manifest   `json:"target,omitempty"`
	Compatible   bool                `json:"compatible"`
	Rollback     bool                `json:"rollback"`
	MinAvailable int                 `json:"minAvailable"`
	Batches      []Batch             `json:"batches"`
	Blockers     []string            `json:"blockers,omitempty"`
	Warnings     []string            `json:"warnings,omitempty"`
	Baseline     *simulation.Metrics `json:"baseline,omitempty"`
}

// A rollout records the frozen plan and the current batch, not a second
// copy of mutable agent state. Index is zero-based. Revision guards retries.
type Rollout struct {
	Plan     Plan     `json:"plan"`
	Index    int      `json:"index"`
	Phase    string   `json:"phase"` // ready, entering, maintenance, complete or aborted
	Revision int64    `json:"revision"`
	Started  int64    `json:"started"`
	Blockers []string `json:"blockers,omitempty"`
}

type View struct {
	Current release.Manifest `json:"current"`
	Agents  []Agent          `json:"agents"`
	Rollout *Rollout         `json:"rollout,omitempty"`
}

type Command struct {
	Request
	Action   string `json:"action"` // start, advance, abort
	Revision int64  `json:"revision,omitempty"`
}

type Finding struct {
	Check  string `json:"check"`
	Level  string `json:"level"` // ok, warning or error
	Detail string `json:"detail"`
	Remedy string `json:"remedy,omitempty"`
}

type Diagnostics struct {
	Findings []Finding `json:"findings"`
}
