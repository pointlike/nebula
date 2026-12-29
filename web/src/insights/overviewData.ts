import { duration } from "../timing.ts"
import type { Plot } from "./chartData"
import { pipelineId } from "./performance.ts"
import { cacheRate, firstPass, rate, type Finding, type MetricKey, type Overview, type Stats } from "./types.ts"

type Measure = Pick<Plot, "title" | "unit" | "format"> & { read: (s: Stats) => number | undefined }
const count = new Intl.NumberFormat().format
export const percent = (n: number) => `${+n.toFixed(1)}%`
const time = (title: string, read: Measure["read"]): Measure => ({ title, read, unit: "duration", format: duration })
const ratio = (title: string, read: Measure["read"]): Measure => ({ title, read, unit: "percent", format: percent })

export const measures: Record<MetricKey, Measure> = {
  runs: { title: "Runs", read: s => s.count, format: count },
  success: ratio("Success", rate),
  firstPass: ratio("First pass", firstPass),
  duration: time("P95 duration", s => s.p95Us),
  queue: time("P95 queue", s => s.p95QueueUs),
  cache: ratio("Cache hit rate", cacheRate),
  median: time("Median duration", s => s.p50Us),
  execution: time("Execution time", s => s.executionUs),
}

export function reading(metric: MetricKey, stats?: Stats) {
  if (stats && (stats.count || metric === "runs")) return measures[metric].read(stats)
}

export function display(metric: MetricKey, stats?: Stats) {
  const value = reading(metric, stats)
  return value == null ? "—" : measures[metric].format(value)
}

export function change(metric: MetricKey, current: Stats, previous?: Stats) {
  const now = reading(metric, current), before = reading(metric, previous)
  const isRate = measures[metric].unit === "percent"
  if (now == null || before == null || (!isRate && !before)) return
  const n = +(isRate ? now - before : (now - before) / before * 100).toFixed(1)
  const tone = metric === "runs" || !n ? "mute" : isRate === (n > 0) ? "green" : "red"
  return { tone, text: `${n > 0 ? "+" : n < 0 ? "−" : ""}${Math.abs(n)}${isRate ? " pp" : "%"}` }
}

// Both series use the current bucket axis. Preserve holes and ignore any
// excess prior buckets instead of shifting values to the nearest observation.
export function trendPlot(metric: MetricKey, report: Overview): Plot {
  const { title, unit, format } = measures[metric]
  const values = report.series.map(b => reading(metric, b))
  const lines: Plot["lines"] = [{ label: "Current", color: "var(--accent)", values }]
  if (report.previousSeries?.length) lines.push({
    label: "Previous", color: "var(--faint)", dashed: true,
    values: report.series.map((_, i) => reading(metric, report.previousSeries?.[i])),
  })
  return { title, unit, format, lines, fit: true }
}

export const preview = 5

// Prioritize distinct pipelines and reserve a place for a speedup when
// available. Keep the server's ranking within each filter and the remainder.
export function findingGroups(list: Finding[]) {
  const Improvements = list.filter(f => f.kind === "improvement")
  const Regressions = list.filter(f => f.kind !== "improvement")
  const featured = new Set<Finding>()
  const seen = new Set<string>()
  for (const f of Regressions) {
    const key = pipelineId(f)
    if (seen.has(key)) continue
    seen.add(key)
    featured.add(f)
    if (featured.size === preview - (Improvements.length ? 1 : 0)) break
  }
  if (Improvements.length) featured.add(Improvements[0])
  return { All: [...featured, ...list.filter(f => !featured.has(f))], Regressions, Improvements }
}

// Cohorts are newest first. Failure observations are binary (1 = failed).
export function findingValues(f: Finding) {
  return [...f.recent.samples, ...(f.previous?.samples ?? [])].reverse().map(s => s.value)
}

// Stable ties retain the report's order (newest runs first). Missing
// measurements rank below recorded zeros, even in a very sparse selection.
export function highest<T>(items: T[], read: (item: T) => number | undefined) {
  return [...items].sort((a, b) => (read(b) ?? -1) - (read(a) ?? -1))
}
