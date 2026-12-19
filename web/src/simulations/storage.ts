import { faultTargets, type Draft } from "../simulation.ts"
import type { Study } from "./study"

function isDraft(d: Draft) {
  return typeof d?.name === "string" && d.name.trim() && typeof d.duration === "string" &&
    typeof d.sweep === "string" && [d.seed, d.iterations, d.frequency, d.transferSpeed].every(Number.isFinite) &&
    d.expectations && typeof d.expectations === "object" &&
    [d.steps, d.fleet, d.workload].every(rows => Array.isArray(rows) && rows.every(r => typeof r?.name === "string")) &&
    Array.isArray(d.agents) && d.agents.every(a => typeof a?.id === "string") &&
    Array.isArray(d.faults) && d.faults.every(f => f && Object.hasOwn(faultTargets, f.type) &&
      typeof f.at === "string" && typeof f.duration === "string" && typeof f.target === "string" &&
      faultTargets[f.type].some(t => t === f.scope))
}

// Keep user-specific overrides in this tab only.
export function library(user?: string) {
  const key = `nebula:scenarios:v1:${JSON.stringify(user ?? null)}`
  function load(): Study[] {
    try {
      const rows = JSON.parse(sessionStorage.getItem(key) || "[]")
      if (!Array.isArray(rows)) return []
      return rows.filter(isDraft).map(draft => ({ source: "history", draft }))
    } catch { return [] }
  }
  function save(items: Study[]) {
    try {
      sessionStorage.setItem(key, JSON.stringify(items.map(s => s.draft)))
      return true
    } catch { return false }
  }
  return { load, save }
}
