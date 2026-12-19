package main

import (
	"cmp"
	"fmt"
	"strings"

	"nebula/internal/access"
	"nebula/internal/binding"
	"nebula/internal/engine"
	"nebula/internal/forecast"
	"nebula/internal/runs"
	"nebula/internal/scheduler"
)

const explainLimit = 100

// Project a small allowlist. Neither scheduler.Work (options, fleet-wide
// blockers) nor engine.Node (errors, attempt history) is a public diagnosis.
type diagnosis struct {
	Code   string `json:"code"`
	Reason string `json:"reason"`
	Hint   string `json:"hint,omitempty"`
}

type workExplanation struct {
	Forecast   *forecast.Estimate `json:"forecast,omitempty"`
	Progress   *engine.Progress   `json:"progress,omitempty"`
	Invocation int                `json:"invocation"`
	Name       string             `json:"name"`
	State      string             `json:"state"`
	Agent      string             `json:"agent,omitempty"`
	Dependency int                `json:"dependency,omitempty"`
	diagnosis
}

type runExplanation struct {
	Forecast  *forecast.Prediction `json:"forecast,omitempty"`
	Progress  *engine.Progress     `json:"progress,omitempty"`
	Run       string               `json:"run"`
	Status    string               `json:"status"`
	Phase     string               `json:"phase,omitempty"`
	Executing int                  `json:"executing,omitempty"`
	Queued    int                  `json:"queued,omitempty"`
	diagnosis
	Failed    int               `json:"failed,omitempty"`
	Blocked   int               `json:"blocked,omitempty"`
	Work      []workExplanation `json:"work"`
	Truncated bool              `json:"truncated,omitempty"`
}

func (c *coordinator) explainRun(u access.Principal, id string, d runs.Detail, snap scheduler.Snapshot) runExplanation {
	r := runExplanation{Run: id, Status: d.Status, Phase: d.Phase,
		Executing: d.Executing, Queued: d.Queued, Work: []workExplanation{}}
	admin := u.Admin()
	if d.Status == "queued" || d.Reason == "run_group" {
		r.diagnosis = diagnosis{"run_group", "waiting for a run group", "Check the pipeline concurrency policy."}
		return r
	}
	switch d.Status {
	case "failed":
		r.explainFailure(&d.Trace, admin)
	case engine.Canceled:
		r.diagnosis = diagnosis{"canceled", "run canceled", "Check cancellation requests and the run timeout."}
	case "passed":
		r.diagnosis = diagnosis{"passed", "run completed successfully", ""}
	case "interrupted":
		r.diagnosis = diagnosis{"interrupted", "heartbeat overdue", "Check outstanding attempts for side effects before resuming."}
	case "superseded":
		r.diagnosis = diagnosis{"superseded", "replaced by a newer run", "Check the pipeline concurrency policy."}
	case engine.Waiting:
		r.diagnosis = diagnosis{"waiting", "run suspended", "Check pending signals, children and timers in the run view."}
		for i := range d.Nodes {
			n := &d.Nodes[i]
			if n.Status != engine.Waiting {
				continue
			}
			if len(r.Work) == explainLimit {
				r.Truncated = true
				break
			}
			reason := "waiting for " + n.Kind
			if n.Kind == "step" {
				reason = "waiting for retry backoff"
			}
			r.Work = append(r.Work, workExplanation{Invocation: int(n.ID), Name: brief(n.Name), State: n.Status,
				diagnosis: diagnosis{"waiting", reason, ""}})
		}
	default:
		r.diagnosis = diagnosis{cmp.Or(d.Phase, "running"), "run in progress", ""}
		r.Truncated = snap.Total+len(snap.Active) > explainLimit
		if d.Reason == "starting" {
			r.Reason = "waiting for initial work"
		} else if d.Queued+d.Executing > 0 {
			r.Reason = fmt.Sprintf("%d queued, %d executing", d.Queued, d.Executing)
		}
		for _, batch := range [][]scheduler.Work{snap.Waiting, snap.Active} {
			for i := range batch {
				w := &batch[i]
				if len(r.Work) == explainLimit {
					return r
				}
				if w.Run != id || w.Invocation < 1 || w.Invocation > len(d.Nodes) {
					continue
				}
				item := workExplanation{Invocation: w.Invocation, Name: brief(d.Nodes[w.Invocation-1].Name), State: w.State}
				if w.Agent != "" && u.Agent(u.Name, "view", w.Agent, c.agentPool(w.Agent)) {
					item.Agent = w.Agent
				}
				item.diagnosis = explainPlacement(w, snap.Agents, admin)
				r.Work = append(r.Work, item)
			}
		}
	}
	return r
}

// Prioritize failed producers over blocked consumers even on a wide fan-out.
func (r *runExplanation) explainFailure(d *engine.Trace, admin bool) {
	r.diagnosis = explainIssue(d.Failure)
	for _, state := range []string{"failed", "blocked"} {
		for i := range d.Nodes {
			n := &d.Nodes[i]
			if n.Status != state || n.Kind == "pipeline" || n.Kind == "join" {
				continue
			}
			if state == "failed" {
				r.Failed++
			} else {
				r.Blocked++
			}
			if len(r.Work) == explainLimit {
				r.Truncated = true
				continue
			}
			item := workExplanation{Invocation: int(n.ID), Name: brief(n.Name), State: state}
			if state == "failed" {
				item.diagnosis = explainIssue(n.Failure)
				if r.Code == "pipeline" {
					r.diagnosis = item.diagnosis
					r.Reason = fmt.Sprintf("invocation %d (%q): %s", n.ID, item.Name, item.Reason)
				}
			} else {
				item.explainBlocked(n, d.Nodes, r.Code, admin)
			}
			r.Work = append(r.Work, item)
		}
	}
}

func (item *workExplanation) explainBlocked(n *engine.Node, nodes []engine.Node, code string, admin bool) {
	// Failed control dependencies can still permit execution. Only a
	// data edge proves that a required value was unavailable.
	for _, dep := range n.Data {
		upstream := &nodes[dep-1]
		if upstream.Status == "failed" || upstream.Status == "blocked" {
			item.Dependency = int(dep)
			item.diagnosis = diagnosis{"blocked_dependency", fmt.Sprintf("dependency %d (%.128q) %s", dep, upstream.Name, upstream.Status),
				"Check the upstream invocation before rerunning this step."}
			return
		}
	}
	item.diagnosis = diagnosis{"blocked", "run failed before completion", "Check the run failure first."}
	// Preflight failures can precede the first attempt. The journal
	// does not record a grant snapshot or the private error here.
	if code == "pipeline" && n.Attempts == 0 && n.Kind == "step" && isExtension(cmp.Or(n.Handler, n.Name)) {
		item.Hint = "Check that the coordinator grants this extension."
		if admin {
			item.Hint += " Compare nebula extensions with the required --extension DIR."
		}
	}
}

func explainIssue(issue *engine.Failure) diagnosis {
	if issue == nil {
		return diagnosis{"failed", "execution failed", "Check the pipeline definition and input validation."}
	}
	switch issue.Kind {
	case "agent_access":
		return diagnosis{"agent_access", scheduler.ErrAccess.Error(), "Ask an administrator to check the execution account's binding grants and permitted agents: nebula access check ACCOUNT PROJECT/PIPELINE"}
	case "binding":
		return diagnosis{"binding", "binding check failed", "Check the declared binding name and type, handler grant and coordinator --bindings file."}
	case "environment":
		return diagnosis{"environment", "environment check failed", "Check the image, platform and execution grants with nebula env check."}
	case "invalid-result":
		return diagnosis{"invalid-result", "invalid result", "Check the handler's JSON output and cleanup. Side effects may already have occurred; verify before rerunning."}
	case "invalid-input":
		return diagnosis{"invalid-input", "invalid step input", "Check the step arguments against the handler input contract."}
	case "process":
		reason := "process failed"
		if issue.ExitCode != nil {
			reason = fmt.Sprintf("process exited with code %d", *issue.ExitCode)
		}
		return diagnosis{"process", reason, "Check the command and its logs if you have log access."}
	case "indeterminate":
		return diagnosis{"indeterminate", "outcome unknown", "Verify side effects before repeating work."}
	case "cleanup":
		return diagnosis{"cleanup", "cleanup failed", "Check workspace and resource cleanup before rerunning."}
	case "scheduling":
		return diagnosis{"scheduling", "scheduling failed", "Check queue limits, concurrency groups and workspace affinity."}
	case "pipeline":
		return diagnosis{"pipeline", "pipeline failed", "Check the pipeline definition, inputs and required handler grants."}
	default:
		return diagnosis{"step_failed", "step failed", "Check the step contract and logs if you have log access."}
	}
}

func brief(s string) string {
	const limit = 128
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit], "") + "…"
}

// Besides exec, only namespaced extensions support bindings.
func isExtension(handler string) bool {
	return handler != "exec" && binding.Supports(handler)
}

// Placement's coarse "no matching agent" includes several distinct causes.
// Prefer the agent that passed the most checks, in scheduler mismatch order.
// Inspect sorts agents by ID, so ties don't depend on map iteration.
func closestMismatch(w *scheduler.Work, agents []scheduler.AgentState) string {
	best, rank := w.Reason, 0
	for i := range agents {
		why := w.Blocked[agents[i].ID]
		var score int
		switch why {
		case scheduler.ErrAccess.Error():
			score = 1
		case "handler unavailable":
			score = 2
		case "pool mismatch":
			score = 3
		case "OS mismatch", "architecture mismatch":
			score = 4
		case "container execution not granted", "container network access not granted",
			"a container environment is required for execution", "environment platform mismatch":
			score = 5
		default:
			if strings.HasPrefix(why, "missing label: ") {
				return why
			}
		}
		if score > rank {
			best, rank = why, score
		}
	}
	return best
}

func explainPlacement(w *scheduler.Work, agents []scheduler.AgentState, admin bool) diagnosis {
	if w.State != "queued" {
		return diagnosis{"active", "attempt " + w.State, ""}
	}
	reason := w.Reason
	if reason == "no matching agent" {
		reason = closestMismatch(w, agents)
	}
	switch reason {
	case scheduler.ErrAccess.Error():
		// At least one offline agent is still allowed, otherwise the
		// scheduler would have rejected admission permanently.
		return diagnosis{"agent_offline", "no permitted agent online", "Check execution grants, pipeline boundaries and agent connections."}
	case "handler unavailable":
		if isExtension(w.Handler) {
			hint := "Ask an administrator to check the agent's extension bundle against the coordinator grant."
			if admin {
				hint = "Start an agent with the matching --extension DIR. Compare bundle digests with: nebula extension inspect " + brief(w.Handler)
			}
			return diagnosis{"extension_unavailable", "extension handler unavailable", hint}
		}
		return diagnosis{"handler_unavailable", reason, "Check the handler grant on an eligible agent, including host or container execution for exec."}
	case "binding unavailable":
		hint := "Ask an administrator to check that one eligible agent has all required bindings."
		if admin {
			hint = bindingHint(w, agents)
		}
		return diagnosis{"binding_unavailable", reason, hint}
	case "container execution not granted", "container network access not granted",
		"a container environment is required for execution", "environment platform mismatch":
		return diagnosis{"environment", reason, "Check the pinned platform, --container-runtime and any required --allow-container-network grant."}
	case "pool mismatch", "OS mismatch", "architecture mismatch":
		hint := "Compare the step's requires with permitted agent pools and platforms."
		if admin {
			req := w.Options.Requires
			hint += fmt.Sprintf(" Check pool=%.128q os=%.128q arch=%.128q with nebula agents --json", req.Pool, req.OS, req.Arch)
		}
		return diagnosis{"placement_mismatch", reason, hint}
	case "request exceeds agent capacity":
		hint := "Reduce the request or use a larger eligible agent."
		if admin {
			req := w.Options.Resources
			hint += fmt.Sprintf(" Compare %d millicores, %s memory and %s disk with nebula agents --json", req.CPUMillis, formatSize(req.Memory), formatSize(req.Disk))
		}
		return diagnosis{"agent_capacity", reason, hint}
	case "matching agent draining":
		return diagnosis{"agent_draining", reason, "Check maintenance and drain status or connect another matching agent."}
	case "agent concurrency limit", "waiting for free resources", "workspace disk reserved", "reserved for critical work", "capacity protected for older work":
		return diagnosis{"capacity_busy", reason, "Wait for capacity to free up or add a matching agent."}
	case "queue paused":
		return diagnosis{"queue_paused", reason, "Ask an administrator to review the queue and use nebula unpause QUEUE when ready."}
	case "queue run limit", "run parallelism limit", "concurrency group limit":
		return diagnosis{"concurrency_limit", reason, "Wait for active work to finish or review the concurrency limit."}
	}
	// Some scheduler strings include an agent ID or a user-supplied label.
	// Never forward one verbatim, including unknown reasons from future versions.
	if label, ok := strings.CutPrefix(reason, "missing label: "); ok {
		hint := "Compare requires.labels with the labels on eligible agents."
		if admin {
			hint += fmt.Sprintf(" Check for %.128q with nebula agents.", label)
		}
		return diagnosis{"missing_label", "missing required label", hint}
	}
	if strings.HasPrefix(reason, "collecting capacity on ") {
		return diagnosis{"capacity_busy", "collecting capacity", "Wait for active work to release resources."}
	}
	return diagnosis{"no_match", "no matching agent", "Check agent connections, execution grants and step requirements."}
}

// An agent that failed an earlier gate (including access) cannot satisfy
// the request. Distinguish a missing pin from pins split across agents.
func bindingHint(w *scheduler.Work, agents []scheduler.AgentState) string {
next:
	for _, req := range w.Options.Bindings {
		for i := range agents {
			a := &agents[i]
			if w.Blocked[a.ID] != w.Reason {
				continue
			}
			if have, ok := binding.Find(a.Bindings, req.Name); ok && have.Type == req.Type {
				continue next
			}
		}
		return fmt.Sprintf("No matching agent provides %s. Compare --bindings with the coordinator: nebula resource inspect %s", req.Scope(), req.Name)
	}
	return "The bindings are split across agents. Check nebula resources and provide all required bindings on one eligible agent."
}
