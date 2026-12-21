import type { Agent, Boundary } from "../AdminAccess"
import type { Grant } from "../session"

// One vocabulary for the grant picker, role reference, matrix and explorer.
// The action list itself comes from the live check or the shared grant projection.
const catalogScope = "*, project or project/pipeline"
const agentScope = "pool:NAME or agent:ID"
export const groups = [
  { group: "Pipelines", scope: catalogScope, items: [
    ["viewer", "View catalog metadata and run history."],
    ["runner", "Viewer + launch the current revision."],
    ["operator", "Runner + cancel and resume runs."],
    ["maintainer", "Operator + change operational defaults and pipeline state."],
  ] },
  { group: "Sensitive capabilities", scope: catalogScope, sensitive: true, items: [
    ["logs", "View the pipeline and read run logs."],
    ["previews", "View the pipeline and inspect data previews."],
    ["artifacts", "View the pipeline and download exported artifacts."],
    ["signal", "View the pipeline and send signals to runs."],
    ["publish", "View the pipeline, read source and publish definitions."],
  ] },
  { group: "Agents, pools & bindings", scope: agentScope, agents: true, items: [
    ["view", "See an agent or all agents in a pool."],
    ["use", "View and run on agents, or use an exact named binding."],
    ["manage", "View, drain and resume agents. Does not grant execution."],
  ] },
  { group: "Instance", scope: "*", sensitive: true, items: [
    ["admin", "Full control of this instance, including accounts and credentials."],
  ] },
]
export const roles = groups.flatMap(group => group.items.map(([role, description]) => ({
  role, description, scope: role === "use" ? `${agentScope}, secret:NAME or resource:NAME` : group.scope,
  agents: group.agents, sensitive: group.sensitive,
})))

export const capabilities = [
  { action: "view", label: "View", title: "View catalog & history", role: "viewer" },
  { action: "run", label: "Run", title: "Launch runs", role: "runner" },
  { action: "operate", label: "Operate", title: "Cancel & resume runs", role: "operator" },
  { action: "maintain", label: "Maintain", title: "Change settings", role: "maintainer" },
  { action: "logs", label: "Logs", title: "Read logs", role: "logs" },
  { action: "previews", label: "Previews", title: "Inspect previews", role: "previews" },
  { action: "artifacts", label: "Artifacts", title: "Download artifacts", role: "artifacts" },
  { action: "signal", label: "Signal", title: "Send signals", role: "signal" },
  { action: "publish", label: "Publish", title: "Read source & publish", role: "publish" },
]
export type Capability = typeof capabilities[number]

export function actionStatus(actions: string[], action: string, disabled = false, delegated = false) {
  if (disabled) return "Disabled"
  if (actions.includes(action)) return "Granted"
  if (action === "publish" && actions.includes("sources")) return "Source only"
  if (delegated && (action === "publish" || action === "maintain")) return "Admin only"
  return "Not granted"
}

export function grantProblem(grant: Grant) {
  const { role, scope, subject } = grant
  const info = roles.find(r => r.role === role)
  if (!info || (subject === "system:automation" && role !== "use")) return "Choose an available role."
  const valid = role === "admin" ? scope === "*"
    : info.agents ? /^(pool|agent):[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}$/.test(scope)
      || role === "use" && /^(secret|resource):[a-zA-Z0-9][a-zA-Z0-9_.-]{0,63}$/.test(scope)
    : scope === "*" || /^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99}(\/[a-zA-Z0-9][a-zA-Z0-9_.-]{0,99})?$/.test(scope)
  return valid ? "" : `For ${role}, enter ${info.scope}.`
}

export function coverage({ role, scope }: Grant) {
  if (role === "admin") return "Full control of this instance, including accounts and credentials."
  if (scope === "*") return "All current and future projects and pipelines."
  if (scope.startsWith("pool:")) return "All agents in this pool, including future additions."
  if (scope.startsWith("agent:")) return "This agent only."
  if (scope.startsWith("resource:")) return "This resource, including its nested credentials."
  if (scope.startsWith("secret:")) return "This named secret only."
  return scope.includes("/") ? "This pipeline only." : "All current and future pipelines in this project."
}

// Undefined means unrestricted. An empty intersection must never become
// unrestricted (e.g. the project requires pool A, the pipeline requires B).
function intersection(parent?: string[], child?: string[]) {
  if (!parent?.length) return child?.length ? new Set(child) : undefined
  if (!child?.length) return new Set(parent)
  const allowed = new Set(parent)
  return new Set(child.filter(item => allowed.has(item)))
}

export function boundaryPreview(project: Boundary | undefined, pipeline: Boundary | undefined, inventory: Agent[]) {
  const pools = intersection(project?.pools, pipeline?.pools)
  const agents = intersection(project?.agents, pipeline?.agents)
  let count = 0
  for (const agent of inventory) {
    if (!agent.disabled && (!pools || pools.has(agent.pool)) && (!agents || agents.has(agent.id))) count++
  }
  return { count, conflict: pools?.size === 0 || agents?.size === 0 }
}

export function pinStatus(pin?: string, current?: string) {
  if (!pin) return ""
  if (!current) return "Current revision unavailable"
  return pin === current ? "Current revision" : "Revision mismatch"
}
