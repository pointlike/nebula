import type { Action, Agent, Rollout } from "../fleet"

export const unique = (values: string[]) => [...new Set(values.filter(Boolean))].sort()
export const platform = (a: Agent) => [a.os, a.arch].filter(Boolean).join("/") || "Unknown"
export const holds = (a: Agent) => [a.maintenance && "Maintenance", a.manualDrain && "Manual drain", a.quarantined && "Quarantine"].filter(Boolean).join(" · ")
export const accepting = (a: Agent) => a.state === "available" && a.connected && a.healthy &&
  !a.draining && !a.manualDrain && !a.maintenance && !a.quarantined
export const status = (a: Agent) => a.state || (a.draining ? "draining" : "registered")

export function canApply(a: Agent, action: Action) {
  switch (action) {
    case "enter": return !a.maintenance
    case "exit": return !!a.maintenance
    case "drain": return !a.manualDrain
    case "undrain": return !!a.manualDrain
    case "quarantine": return !a.quarantined
    case "release": return !!a.quarantined
  }
}

// Only maintenance exit and quarantine release require clearance. In
// particular, removing a manual drain can let pinned work finish.
export function blocker(a: Agent, action: Action, upgrading?: Set<string>) {
  if (action !== "exit" && action !== "release") return ""
  if (action === "exit" && upgrading?.has(a.id)) return "advance or abort the active upgrade first"
  if (a.blockers?.length) return a.blockers.join(", ") || "maintenance blocked"
  if (!a.connected) return "agent offline"
  if (!a.healthy) return a.problem || "agent unhealthy"
  if (a.running || a.pins || a.pending || a.receipts) return "outstanding work"
  return ""
}

export function upgradeBatch(rollout?: Rollout) {
  return new Set(rollout && (rollout.phase === "entering" || rollout.phase === "maintenance")
    ? rollout.plan.batches[rollout.index]?.ids : [])
}

export function safeToStop(a: Agent, live: boolean) {
  return live && a.state === "maintenance" && !!a.maintenance && !a.quarantined && !blocker(a, "exit")
}

export const dimensions = { slots: "Slots", cpuMillis: "CPU", memory: "Memory", disk: "Disk" }
export type Dimension = keyof typeof dimensions

// Keep bytes and millicores unrounded for meters and percentages. A single
// unlimited member makes the aggregate limit unbounded too.
export function allocation(agents: Agent[], key: Dimension) {
  let used = 0, total = 0, reserved = 0, unmetered = false
  for (const a of agents) {
    const limit = key === "slots" ? a.maxConcurrent : a.capacity[key]
    if (!limit) unmetered = true
    total += limit
    used += key === "slots" ? a.running : a.used[key]
    reserved += key === "slots" ? 0 : a.reserved[key]
  }
  return { used, total: unmetered ? 0 : total, reserved }
}

export const metrics = {
  connected: "Connected agents", slots: "Most slots in use first", cpuMillis: "Highest CPU allocation first", memory: "Highest memory allocation first",
}
export type MetricKey = keyof typeof metrics
export const initial = { query: "", pool: "", state: "", platform: "", health: "", labels: [] as string[], metric: "" as MetricKey | "" }
export type Filters = typeof initial

export function matching(agents: Agent[], f: Filters) {
  const query = f.query.trim().toLowerCase()
  const rows = agents.filter(a =>
    (!query || [a.id, a.pool, platform(a), ...(a.labels || []), ...(a.handlers || [])].join(" ").toLowerCase().includes(query)) &&
    (!f.pool || f.pool === a.pool) && (!f.state || f.state === status(a)) &&
    (!f.health || a.healthy === (f.health === "Healthy")) && (!f.platform || f.platform === platform(a)) &&
    f.labels.every(tag => a.labels?.includes(tag)) && (f.metric !== "connected" || a.connected))
  const key = f.metric
  if (key && key !== "connected") {
    const used = (a: Agent) => key === "slots" ? a.running : a.used[key]
    rows.sort((a, b) => used(b) - used(a))
  }
  return rows
}

// This is current provider coverage. The planner separately forecasts
// historical workloads and accounts for per-run placement constraints.
export function coverage(agents: Agent[], ids: Set<string>) {
  const available = agents.filter(accepting)
  const remaining = available.filter(a => !ids.has(a.id)), removed = available.filter(a => ids.has(a.id))
  function lost(get: (a: Agent) => string[], wildcard = false) {
    const kept = new Set(remaining.flatMap(get))
    if (wildcard && kept.has("*")) return []
    return unique(removed.flatMap(get)).filter(item => !kept.has(item))
  }
  const warnings = [
    ["Pools", lost(a => [a.pool])], ["Labels", lost(a => a.labels || [])],
    ["Handlers", lost(a => a.handlers || [], true)], ["Bindings", lost(a => a.bindings?.map(b => b.name) || [])],
  ] as const
  return { count: remaining.length, warnings: warnings.filter(([, items]) => items.length) }
}
