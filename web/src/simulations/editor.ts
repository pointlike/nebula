import type { Draft, Target, Workload } from "../simulation.ts"
import { parseUs } from "./time.ts"

export type Fault = Draft["faults"][number]
export type Agent = Workload["agents"][number]
type Pool = Draft["fleet"][number]
type Fleet = Pick<Draft, "agents" | "fleet">
type Choices = { items: string[]; has: (name: string) => boolean }

export const pageSize = 8

// Only refilter when the query or source changes. Paging, typing a value
// and switching targets within a page don't need to search the catalog.
export function matching(names: string[], query: string) {
  const q = query.trim().toLowerCase()
  return q ? names.filter(name => (name || "Unpooled").toLowerCase().includes(q)) : names
}

export function page(names: string[], offset: number) {
  const last = Math.max(0, Math.ceil(names.length / pageSize) - 1) * pageSize
  const start = Math.max(0, Math.min(last, offset))
  return { start, items: names.slice(start, start + pageSize) }
}

function choices(items: string[]): Choices {
  const keys = new Set(items)
  return { items, has: name => keys.has(name) }
}

// The summary contains one profile per ID across the entire window, not
// one fleet per snapshot. Group it once, independently of draft edits.
export function catalog(w: Workload) {
  const agents = new Map<string, Agent>()
  const members = new Map<string, string[]>()
  for (const agent of w.agents ?? []) {
    agents.set(agent.id, agent)
    const group = members.get(agent.pool)
    if (group) group.push(agent.id)
    else members.set(agent.pool, [agent.id])
  }
  return {
    agents, members, ids: [...agents.keys()], pools: [...members.keys()],
    pipeline: choices(w.pipelines ?? []), step: choices(w.names ?? []),
  }
}
export type Catalog = ReturnType<typeof catalog>

// Iterate only the saved keys, not every name in the catalog.
export function splitEdits(keys: Iterable<string>, catalog: { has: (key: string) => boolean }) {
  const edited: string[] = [], missing: string[] = []
  for (const key of keys) {
    if (catalog.has(key)) edited.push(key)
    else missing.push(key)
  }
  return { edited, missing }
}

// Keep edited-only pages stable while changing an existing override.
function replace<T>(rows: T[], index: number, row: T, reset: boolean) {
  if (index < 0) return reset ? rows : [...rows, row]
  const next = rows.slice()
  if (reset) next.splice(index, 1)
  else next[index] = row
  return next
}

export function named<T extends { name: string }>(rows: T[], row: T, reset: boolean) {
  return replace(rows, rows.findIndex(r => r.name === row.name), row, reset)
}

export function poolEdit(rows: Pool[], name: string, key: "replicas" | "extraReplicas" | "slots", value?: number) {
  const index = rows.findIndex(r => r.name === name)
  const row: Pool = { ...rows[index], name }
  if (value == null) delete row[key]
  else {
    row[key] = value
    if (key === "replicas") delete row.extraReplicas
    if (key === "extraReplicas") delete row.replicas
  }
  return replace(rows, index, row, row.replicas == null && row.extraReplicas == null && row.slots == null)
}

export function agentEdits(rows: Draft["agents"], agent: Agent, patch: Partial<Draft["agents"][number]>) {
  const id = agent.id
  const index = rows.findIndex(r => r.id === id)
  const edit = { ...(rows[index] ?? { id, remove: false }), ...patch }
  if (patch.cpuMillis === agent.capacity.cpuMillis) delete edit.cpuMillis
  if (patch.slots === agent.maxConcurrent) delete edit.slots
  return replace(rows, index, edit, !edit.remove && edit.cpuMillis == null && edit.slots == null)
}

// Same ID convention as scenario(). Don't serialize partial drafts here:
// a missing saved profile must not prevent fixing a different agent.
export const replacement = (id: string) => `${id}~replacement`
const cloneSuffix = /~sim-\d+$/

export function changeAgents(d: Draft, c: Catalog, agents: Draft["agents"]) {
  if (!d.faults.some(f => f.scope === "agent")) return { agents, faults: d.faults }
  const before = new Map(d.agents.filter(a => !a.remove).map(a => [replacement(a.id), a.id]))
  const after = new Set(agents.filter(a => !a.remove).map(a => a.id))
  const faults = d.faults.map(f => {
    if (f.scope !== "agent") return f
    // A real ID may itself end in ~sim-1.
    const suffix = c.agents.has(f.target) ? "" : f.target.match(cloneSuffix)?.[0] ?? ""
    const profile = f.target.slice(0, f.target.length - suffix.length)
    const id = before.get(profile) ?? profile
    const target = (after.has(id) ? replacement(id) : id) + suffix
    return target === f.target ? f : { ...f, target }
  })
  return { agents, faults: faults.some((f, i) => f !== d.faults[i]) ? faults : d.faults }
}

// This index walks only the sparse overrides. A pool row never has to
// search the agent list, even when there are thousands of pools.
export function fleetIndex(c: Catalog, d: Fleet) {
  const agents = new Map(d.agents.map(r => [r.id, r]))
  const pools = new Map(d.fleet.map(r => [r.name, r]))
  const removed = new Map<string, number>()
  for (const edit of agents.values()) {
    const pool = c.agents.get(edit.id)?.pool
    if (edit.remove && pool != null) removed.set(pool, (removed.get(pool) ?? 0) + 1)
  }
  function poolSize(name: string) {
    const recorded = c.members.get(name)?.length ?? 0
    const available = recorded - (removed.get(name) ?? 0)
    const rule = pools.get(name)
    const count = available ? rule?.replicas ?? available + (rule?.extraReplicas ?? 0) : 0
    return { recorded, available, count, rule }
  }
  // An invalid draft can request 10k clones for each of thousands of
  // pools. Don't expand it past the interactive API's entire item budget.
  let clones = 0
  for (const name of pools.keys()) {
    const { available, count } = poolSize(name)
    clones += Math.max(0, count - available)
  }
  return { agents, pools, poolSize, omitClones: clones > 250000 }
}
export type FleetIndex = ReturnType<typeof fleetIndex>

const storage = choices(["s3"])
const service = choices(["coordinator", "database", "network"])

// Match fleet.go on the recorded profiles: remove/replace, keep the lowest
// IDs when shrinking, then clone round-robin. The actual snapshot at the
// time of a fault is only known to the engine.
export function targets(c: Catalog, fleet: FleetIndex): Record<Target, Choices> {
  const { agents, poolSize } = fleet
  function profile(id: string) {
    const edit = agents.get(id)
    if (!edit) return id
    if (!edit.remove) return replacement(id)
  }
  function original(id: string) {
    if (c.agents.has(id)) return id
    const base = id.replace(/~replacement$/, "")
    if (agents.get(base)?.remove === false) return base
  }

  // Checking a saved fault doesn't need to materialize the whole selector.
  const resized = new Map<string, Set<string>>()
  function project(pool: string) {
    const cached = resized.get(pool)
    if (cached) return cached
    const { count } = poolSize(pool)
    const profiles = c.members.get(pool)!.map(profile).filter((id): id is string => !!id).sort()
    const ids = new Set(profiles.slice(0, count))
    const serial = new Map<string, number>()
    for (let i = profiles.length; !fleet.omitClones && i < count; i++) {
      const base = profiles[i % profiles.length]
      let n = serial.get(base) ?? 0
      let id: string
      do { id = `${base}~sim-${++n}` } while (c.agents.has(id) && !agents.has(id))
      serial.set(base, n)
      ids.add(id)
    }
    resized.set(pool, ids)
    return ids
  }
  function hasAgent(id: string) {
    const base = original(id) ?? original(id.replace(cloneSuffix, ""))
    const pool = base == null ? undefined : c.agents.get(base)?.pool
    if (pool == null || base == null) return false
    const { count, available } = poolSize(pool)
    if (!count) return false
    if (count >= available && profile(base) === id) return true
    return count !== available && project(pool).has(id)
  }

  // Only enumerate choices in the open dialog. The 10k engine limit is
  // per snapshot, so never truncate the union of recorded agent IDs.
  function agentNames() {
    if (!agents.size && !fleet.pools.size) return c.ids
    const ids: string[] = []
    for (const [pool, members] of c.members) {
      const { count, available } = poolSize(pool)
      if (!count) continue
      if (count !== available) {
        for (const id of project(pool)) ids.push(id)
      } else {
        for (const member of members) {
          const id = profile(member)
          if (id) ids.push(id)
        }
      }
    }
    return ids
  }
  const hasPool = (name: string) => !!name && poolSize(name).count > 0
  let ids: string[] | undefined, pools: string[] | undefined
  return {
    agent: { has: hasAgent, get items() { return ids ??= agentNames() } },
    pool: { has: hasPool, get items() { return pools ??= c.pools.filter(hasPool) } },
    step: c.step, pipeline: c.pipeline, storage, service,
  }
}

export function windowUs(duration: string, w: Workload) {
  const us = duration.trim() ? parseUs(duration) : 0
  return us === 0 ? w.to - w.from : us
}

export function interval(f: Fault, horizon: number) {
  const start = parseUs(f.at)
  const duration = f.duration.trim() ? parseUs(f.duration) : 0
  if (!(horizon > 0)) return { error: "Check the workload duration." }
  if (!(start >= 0)) return { error: "Enter a start time, such as 0s or 3m." }
  if (start >= horizon) return { error: "Start before the simulation ends." }
  if (!(duration >= 0)) return { error: "Enter a duration like 5m or leave it blank." }
  return { start, end: duration ? Math.min(horizon, start + duration) : horizon }
}

// Pack overlapping marks into separate lanes without reordering fault draws.
export function timeline(faults: Fault[], horizon: number) {
  const ends: number[] = []
  const marks = faults.flatMap((f, index) => {
    const span = interval(f, horizon)
    return span.error == null ? [{ index, start: span.start, end: span.end }] : []
  }).sort((a, b) => a.start - b.start).map(mark => {
    let lane = ends.findIndex(end => end <= mark.start)
    if (lane < 0) lane = ends.length
    ends[lane] = mark.end
    return { ...mark, lane }
  })
  return { marks, lanes: ends.length }
}
