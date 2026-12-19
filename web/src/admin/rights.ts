import type { AccessState } from "../AdminAccess"
import type { Grant } from "../session"

// Display the grants behind a permission. This is a projection for browsing
// and previewing changes, not a launch check: /api/access/effective also
// checks enabled identities, revision pins, boundaries and fleet membership.
export function grantIndex(state: Pick<AccessState, "grants" | "members">) {
  const direct = new Map<string, Grant[]>(), teams = new Map<string, string[]>()
  function append<T>(map: Map<string, T[]>, key: string, value: T) {
    const rows = map.get(key)
    if (rows) rows.push(value)
    else map.set(key, [value])
  }
  for (const grant of state.grants ?? []) append(direct, grant.subject, grant)
  for (const member of state.members ?? []) append(teams, member.name, member.team)
  return (name: string) => {
    const own = direct.get(name) ?? []
    const groups = teams.get(name)
    return groups ? own.concat(groups.flatMap(team => direct.get(team) ?? [])) : own
  }
}

// Keep lookups proportional to the matching scopes, even when comparing
// one account with every pipeline. Replacing the grant list invalidates it.
const indexes = new WeakMap<Grant[], Map<string, Grant[]>>()
function byScope(rows: Grant[]) {
  let index = indexes.get(rows)
  if (!index) {
    index = new Map()
    for (const row of rows) {
      const group = index.get(row.scope)
      if (group) group.push(row)
      else index.set(row.scope, [row])
    }
    indexes.set(rows, index)
  }
  return index
}

const actions = ["view", "run", "operate", "maintain", "logs", "previews", "artifacts", "signal", "publish"]
const roleActions: Record<string, readonly string[]> = {
  viewer: ["view"], runner: ["view", "run"], operator: ["view", "run", "operate"],
  maintainer: ["view", "run", "operate", "maintain"], admin: actions,
  logs: ["view", "logs"], previews: ["view", "previews"], artifacts: ["view", "artifacts"],
  signal: ["view", "signal"], publish: ["view", "publish"],
}
function provides(role: string, action: string) {
  return roleActions[role]?.includes(action) ?? false
}

function applicable(grants: Grant[], scope: string) {
  const index = byScope(grants)
  const global = index.get("*") ?? []
  if (!scope || scope === "*") return global
  const end = scope.indexOf("/")
  return global.concat(end < 0 ? [] : index.get(scope.slice(0, end)) ?? [], index.get(scope) ?? [])
}

export function pipelineSources(grants: Grant[], scope: string, action: string): Grant[] {
  return applicable(grants, scope).filter(g => provides(g.role, action === "sources" ? "publish" : action))
}

export function pipelineRights(grants: Grant[], scope: string, delegated = false) {
  const rows = applicable(grants, scope)
  const restricted = delegated && !rows.some(g => g.role === "admin")
  const allowed = actions.filter(action => !(restricted && action === "maintain") && rows.some(g => provides(g.role, action)))
  return restricted ? allowed.map(a => a === "publish" ? "sources" : a) : allowed
}

export function agentRights(grants: Grant[], id: string, pool: string) {
  const index = byScope(grants)
  if (index.get("*")?.some(g => g.role === "admin")) return ["view", "use", "manage"]
  const rows = (index.get("pool:" + pool) ?? []).concat(index.get("agent:" + id) ?? [])
  return rows.length ? ["view", "use", "manage"].filter(a => a === "view" || rows.some(g => g.role === a)) : []
}
