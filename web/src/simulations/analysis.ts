import type { Draft, Metrics, SimulationReport } from "../simulation.ts"
import { duration } from "../timing.ts"
import { allPassed, count } from "./comparison.ts"
import { parseUs } from "./time.ts"

export type Comparison = NonNullable<SimulationReport["comparisons"]>[number]

export { count }
export const percent = (ratio: number) => `${+(100 * ratio).toFixed(1)}%`
export const p95 = (m: Pick<Metrics, "completed" | "p95Us">) => duration(m.completed ? m.p95Us : undefined)

// A duration rounded for the charts can appear to satisfy a strict limit.
function exactDuration(us: number) {
  if (us < 1000) return duration(us)
  if (us < 1e6) return `${us / 1000}ms`
  const seconds = us % 60e6 / 1e6
  if (us < 60e6) return `${seconds}s`
  return duration(us - us % 60e6) + (seconds ? ` ${seconds}s` : "")
}

export function p95Delta(c: Metrics, row: Metrics) {
  if (!c.p95Us || c.arrivals !== row.arrivals || !allPassed(c) || !allPassed(row)) return
  return +((row.p95Us - c.p95Us) * 100 / c.p95Us).toFixed(1)
}

// The sweep changes demand; only independent step and pool trials can
// support a recommendation about the same workload.
export function sensitivity({ comparisons }: SimulationReport) {
  return (comparisons ?? []).filter(row => row.kind === "pool" || row.kind === "step")
    .sort((a, b) => b.passed - a.passed || (allPassed(a) && allPassed(b) ? a.p95Us - b.p95Us : 0))
}

export function recommendation(report: SimulationReport) {
  const c = report.candidate
  for (const row of sensitivity(report)) {
    if (row.arrivals !== c.arrivals || row.failed > c.failed || row.indeterminate > c.indeterminate ||
        row.blocked > c.blocked || row.completed < c.completed) continue
    const extra = row.passed - c.passed
    if (extra > 0) return { row, benefit: `yields ${count(extra)} more successful ${extra === 1 ? "run" : "runs"}` }
    const change = p95Delta(c, row)
    if (change != null && change < 0) {
      return { row, benefit: `reduces P95 by ${-change}%`, before: p95(c), after: p95(row) }
    }
  }
}

export const sweepMetrics = { p95Us: "P95 duration", maxBacklog: "Peak backlog", unfinished: "Unfinished" }
export type SweepMetric = keyof typeof sweepMetrics

// The engine sorts sweep points by absolute global multiplier. Keep their
// actual spacing and break the line wherever no duration was observed.
export function sweepPlot(rows: Comparison[], metric: SweepMetric) {
  const first = Number(rows[0]?.target), span = Number(rows.at(-1)?.target) - first
  const values = rows.map(r => metric === "p95Us" && !r.completed ? undefined : r[metric])
  const max = Math.max(1, ...values.map(v => v ?? 0))
  const top = max + max % 2
  const spacing = rows.some(r => r.target.length > 4) ? 32 : 16
  let lastLabel = -Infinity, path = ""
  const points = rows.map((row, i) => {
    const x = span ? 100 * (Number(row.target) - first) / span : 50
    const value = values[i]
    const y = value == null ? undefined : 100 - 100 * value / top
    if (y != null) path += `${values[i - 1] == null ? "M" : "L"}${x},${y}`
    const label = i === rows.length - 1 || x <= 100 - spacing && x - lastLabel >= spacing
    if (label) lastLabel = x
    return { row, x, y, label }
  })
  return { points, path, ticks: [top, top / 2, 0] }
}

// Use the engine's exact verdicts (including strict duration comparisons).
// An "iteration N: ..." violation belongs to a later trial, not the candidate.
export function expectations({ candidate: c, violations }: SimulationReport, limits: Draft["expectations"]) {
  const rows: { name: string; expected: string; actual: string; violation?: string }[] = []
  function add(key: keyof typeof limits, name: string, actual: string) {
    const limit = limits[key]
    if (limit == null || limit === "") return
    const expected = typeof limit === "number" ? `${key === "minThroughput" ? "≥" : "≤"} ${limit}`
      : /^[<>=]/.test(limit.trim()) ? limit.trim() : `≤ ${limit.trim()}`
    rows.push({ name, expected, actual, violation: violations?.find(v => v.startsWith(`${key}:`)) })
  }
  add("p95Duration", "P95 duration", c.completed ? exactDuration(c.p95Us) : "No completions")
  add("recoveryTime", "Recovery time", c.unrecovered ? "Not recovered" : exactDuration(c.recoveryUs ?? 0))
  add("maxBacklog", "Peak backlog", count(c.maxBacklog))
  add("maxUnfinished", "Unfinished runs", count(c.unfinished))
  add("indeterminateRuns", "Indeterminate runs", count(c.indeterminate))
  add("failedRuns", "Failed runs", count(c.failed))
  add("minThroughput", "Runs / hour", String(c.throughput))
  return rows
}

// The engine reports elapsed intervals from the first fault through the last
// restoration, then until the pre-fault queue and pending receipts recover.
export function recovery({ candidate: c, durationUs }: SimulationReport, faults: Draft["faults"]) {
  // A fault starting exactly at the horizon is unrecovered with zero
  // elapsed time. The coordinator omits zero-valued recovery fields.
  if (!c.recoveryUs && !c.unrecovered) return
  const total = c.recoveryUs ?? 0
  const active = faults.filter(f => (f.type !== "failure" && f.type !== "timeout" || f.value > 0)
    && parseUs(f.at) <= durationUs)
  const start = c.trace?.find(e => e.type === "fault")?.atUs ??
    (c.unrecovered ? durationUs - total : Math.min(...active.map(f => parseUs(f.at))))
  if (!Number.isFinite(start)) return
  const service = c.serviceRecoveryUs ?? 0
  const workload = c.workloadRecoveryUs ?? total - service
  // At the horizon the service can have returned with no time to drain.
  const restored = !c.unrecovered || workload > 0 || active.length > 0 && active.every(f =>
    parseUs(f.duration) > 0 && parseUs(f.at) + parseUs(f.duration) <= durationUs)
  return {
    start, service, workload,
    restoredAt: restored ? start + service : undefined,
    recoveredAt: c.unrecovered ? undefined : start + total,
  }
}
