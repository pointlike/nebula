import type { AccessState, Boundary, Token } from "../AdminAccess"
import type { Catalog } from "../catalog"
import type { Grant } from "../session"
import { agentRights, pipelineRights } from "./rights.ts"

export type Account = AccessState["accounts"][number]
export type Entry = {
  name: string; account?: Account; members: string[]; tokens: Token[]; pins: Boundary[]
  direct: number; inherited: number; roles: Set<string>
}

// Count inherited grants and index the small role vocabulary for search.
// Only expand the grants themselves when an inspector needs their scopes.
export function directoryIndex(state: AccessState, page: string) {
  const rows = new Map<string, Entry>()
  const teams = page === "teams"
  function insert(name: string, account?: Account) {
    rows.set(name, { name, account, members: [], direct: 0, inherited: 0, roles: new Set(), tokens: [], pins: [] })
  }
  if (teams) {
    for (const team of state.teams ?? []) insert(team)
  } else {
    const prefix = page === "services" ? "service:" : "user:"
    for (const account of state.accounts) if (account.name.startsWith(prefix)) insert(account.name, account)
    for (const token of state.tokens ?? []) rows.get(token.name)?.tokens.push(token)
    if (page === "services") {
      for (const rule of state.boundaries ?? []) if (rule.runAs) rows.get(rule.runAs)?.pins.push(rule)
    }
  }
  const shared = new Map<string, { direct: number; roles: Set<string> }>()
  for (const grant of state.grants ?? []) {
    let entry = rows.get(grant.subject) ?? shared.get(grant.subject)
    if (!entry && !teams && grant.subject.startsWith("team:")) {
      entry = { direct: 0, roles: new Set() }
      shared.set(grant.subject, entry)
    }
    if (!entry) continue
    entry.direct++
    entry.roles.add(grant.role)
  }
  for (const { name, team } of state.members ?? []) {
    const row = rows.get(teams ? team : name)
    if (!row) continue
    row.members.push(teams ? name : team)
    const grants = shared.get(team)
    if (grants) {
      row.inherited += grants.direct
      for (const role of grants.roles) row.roles.add(role)
    }
  }
  return rows
}

type Target = {
  scope: string; kind: "Instance" | "Project" | "Pipeline" | "Pool" | "Agent" | "Binding"
  pool?: string; pin?: Boundary; state?: string
}
type Rights = Target & { actions: string[] }

function actionsFor(grants: Grant[]) {
  const admin = grants.some(g => g.role === "admin")
  const bindings = new Set(grants.filter(g => /^(secret|resource):/.test(g.scope)).map(g => g.scope))
  return (target: Target) => {
    const { kind, scope } = target
    if (kind === "Pool") return agentRights(grants, "", scope.slice(5))
    if (kind === "Agent") return agentRights(grants, scope.slice(6), target.pool || "")
    if (kind === "Binding") return admin || bindings.has(scope) ? ["use"] : []
    const actions = pipelineRights(grants, scope, !!target.pin)
    if (kind === "Instance" && admin) actions.unshift("admin")
    return actions
  }
}

// Include named scopes even if a pipeline or worker isn't currently listed.
// A pool right covers future agents too; an agent right never implies pool use.
export function accessRows(grants: Grant[], state: AccessState, catalog?: Catalog) {
  const rows: Rights[] = []
  if (!grants.length) return rows
  const actionsForTarget = actionsFor(grants)
  function add(target: Target) {
    const actions = actionsForTarget(target)
    if (actions.length) rows.push({ ...target, actions })
  }
  const projects = new Set<string>(), pools = new Set<string>(), bindings = new Set<string>()
  const pipelines = new Map<string, string>(), agents = new Map<string, string>()
  const pins = new Map<string, Boundary>()
  const global = grants.some(g => g.scope === "*")
  const admin = grants.some(g => g.role === "admin")
  for (const { scope } of grants) {
    if (scope.startsWith("pool:")) pools.add(scope.slice(5))
    else if (scope.startsWith("agent:")) agents.set(scope.slice(6), "")
    else if (scope.includes(":")) bindings.add(scope)
    else if (scope.includes("/")) pipelines.set(scope, "")
    else if (scope !== "*") projects.add(scope)
  }
  // Expand only matching scopes before evaluating their actions. A grant on
  // one pipeline shouldn't materialize the whole catalog in the inspector.
  for (const p of catalog?.pipelines ?? []) {
    const scope = `${p.project}/${p.pipeline}`
    if (global) projects.add(p.project)
    if (projects.has(p.project) || pipelines.has(scope)) pipelines.set(scope, p.state)
  }
  for (const a of state.agents ?? []) {
    if (admin && a.pool) pools.add(a.pool)
    if (admin || pools.has(a.pool) || agents.has(a.id)) agents.set(a.id, a.pool)
  }
  for (const rule of state.boundaries ?? []) {
    if (rule.runAs && pipelines.has(rule.scope)) pins.set(rule.scope, rule)
    if (admin) for (const pool of rule.pools ?? []) pools.add(pool)
  }
  add({ kind: "Instance", scope: "*" })
  for (const scope of projects) add({ kind: "Project", scope })
  for (const [scope, status] of pipelines) add({ kind: "Pipeline", scope, state: status, pin: pins.get(scope) })
  for (const pool of pools) add({ kind: "Pool", scope: `pool:${pool}` })
  for (const [id, pool] of agents) add({ kind: "Agent", scope: `agent:${id}`, pool })
  for (const scope of bindings) add({ kind: "Binding", scope })
  return rows
}

// Only the team's contribution is at risk. Compare capabilities, not role
// names: e.g. a direct operator still supplies a removed team's runner grant.
export function removalImpact(grants: Grant[], team: string, state: AccessState, catalog?: Catalog) {
  const removed = grants.filter(g => g.subject === team)
  const remaining = actionsFor(grants.filter(g => g.subject !== team))
  const launch = { lost: 0, kept: 0 }, pools = { lost: 0, kept: 0 }
  const rows = accessRows(removed, state, catalog).map(row => {
    const after = remaining(row)
    const retained = (a: string) => after.includes(a) || a === "sources" && after.includes("publish")
    const lost = row.actions.filter(a => !retained(a))
    const kept = row.actions.filter(retained)
    if (row.kind === "Pipeline" && row.actions.includes("run")) launch[retained("run") ? "kept" : "lost"]++
    if (row.kind === "Pool" && row.actions.includes("use")) pools[retained("use") ? "kept" : "lost"]++
    return { scope: row.scope, lost, kept }
  })
  return { grants: removed.length, launch, pools, rows }
}
