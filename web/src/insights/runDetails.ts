import type { Observation } from "../AppTelemetry"
import type { Run } from "../model"
import type { Recent, Window, Work } from "./types"

// The per-run endpoints omit zero recoveries. Other optional measurements
// are absent when the worker did not report them, including on one side only.
type Counters = { recoveries?: number }
export type Step = Omit<Work, "recoveries"> & Counters & {
  id: number; name: string; status: string; attempts: number; timed: boolean; agent?: string
}
export type Analysis = Omit<Recent, "recoveries"> & Counters & {
  steps: Step[]; criticalPath: number[]; observations: Observation[] | null
}
export type ComparisonData = {
  baseline: Analysis; candidate: Analysis
  steps: {
    name: string; occurrence: number
    baselineId?: number; candidateId?: number; baselineUs: number; candidateUs: number
  }[]
}

const terminal = (status: string) => status === "passed" || status === "failed" || status === "canceled"

export function wallTime(run: Analysis) {
  return terminal(run.status) ? run.durationUs : undefined
}

export function newestTerminal(runs: Run[], params: URLSearchParams, { from, to }: Window) {
  const project = params.get("project"), pipeline = params.get("pipeline")
  return runs.find(r => terminal(r.status) && (!project || r.project === project)
    && (!pipeline || (r.pipeline || r.name) === pipeline)
    && r.startedAt != null && r.startedAt >= from && r.startedAt < to)?.id
}

export function indexRun(run: Analysis) {
  const byId = new Map<number, Step>()
  let attempts = 0
  for (const step of run.steps) {
    byId.set(step.id, step)
    attempts += step.attempts
  }
  const path = run.criticalPath.map(id => byId.get(id)).filter((s): s is Step => !!s)
  const pathTime = path.reduce((total, step) => total + step.executionUs, 0)
  return { ...run, attempts, path, pathTime, byId, critical: new Set(run.criticalPath) }
}
export type IndexedRun = ReturnType<typeof indexRun>

export function change(before?: number, after?: number) {
  if (before == null || after == null) return {}
  const delta = after - before
  const sign = delta < 0 ? "−" : delta > 0 ? "+" : ""
  const percent = before ? Math.abs(100 * delta / before) : undefined
  return {
    delta, sign, tone: delta < 0 ? "green" : delta > 0 ? "red" : "neutral",
    relative: percent == null ? undefined : percent > 0 && percent < .1 ? "<0.1%" : `${sign}${+percent.toFixed(1)}%`,
  }
}

export type ComparisonMetric = "executionUs" | "queueUs" | "cpuUs" | "peakMemoryBytes"

export function measurement(s: Step, metric: ComparisonMetric) {
  // A blocked or cached step did not measure zero work. An in-flight
  // attempt can already contribute queue time before it has completed.
  if (metric === "executionUs" && !s.timed) return
  if (metric === "queueUs" && !s.attempts && !s.queueUs) return
  return s[metric]
}

// The service pairs steps by qualified name and occurrence in graph order.
// IDs refer to one side only, and the times for missing IDs are placeholders.
export function differences(steps: ComparisonData["steps"], baseline: IndexedRun, candidate: IndexedRun, metric: ComparisonMetric) {
  const rows = steps.map(pair => {
    const left = pair.baselineId == null ? undefined : baseline.byId.get(pair.baselineId)
    const right = pair.candidateId == null ? undefined : candidate.byId.get(pair.candidateId)
    const a = left && measurement(left, metric)
    const b = right && measurement(right, metric)
    const inA = left && baseline.critical.has(left.id)
    const inB = right && candidate.critical.has(right.id)
    return {
      name: pair.name, occurrence: pair.occurrence, baseline: left, candidate: right, a, b, ...change(a, b),
      path: inA && inB ? "Both runs" : inA ? "Baseline" : inB ? "Candidate" : "",
    }
  })
  const magnitude = (row: typeof rows[number]) => row.delta == null ? -1 : Math.abs(row.delta)
  rows.sort((a, b) => magnitude(b) - magnitude(a))
  return { rows, max: rows.length ? Math.max(0, magnitude(rows[0])) : 0 }
}
