import type { Identity } from "../catalog"
import { cacheRate, firstPass, rate, type Finding, type MetricKey, type Overview, type Row, type Stats } from "./types.ts"

// The route encodes the whole selector again as a query value. Keep its fields
// distinct even for nested step names, literal percent escapes and colons.
const identity = (pipe: Identity) => [pipe.project, pipe.pipeline].map(encodeURIComponent).join(":")
export const pipelineId = (pipe: Identity) => `pipeline:${identity(pipe)}`
export const stepId = (pipe: Identity, name: string) => `step:${identity(pipe)}:${encodeURIComponent(name)}`
export const findingId = (f: Finding) => `finding:${f.kind}:${identity(f)}:${encodeURIComponent(f.name ?? "")}`

export function performanceItem(report: Overview, inspect: string | null) {
  if (inspect?.startsWith("pipeline:")) return report.pipelines.find(r => pipelineId(r) === inspect)
  if (inspect?.startsWith("step:")) return report.steps.find(r => r.name != null && stepId(r, r.name) === inspect)
  if (inspect?.startsWith("finding:")) return report.findings.find(f => findingId(f) === inspect)
}

export const findingTitles = {
  duration: { title: "Duration increase", measure: "Median duration" },
  improvement: { title: "Duration improvement", measure: "Median duration" },
  failures: { title: "Frequent failures", measure: "Failures" },
  retries: { title: "More retries", measure: "Total retries" },
  queue: { title: "Longer queues", measure: "Median queue time" },
  memory: { title: "Memory pressure", measure: "Median peak as % of requested memory" },
}

export function performanceTitle(inspect: string): string {
  const [type, kind] = inspect.split(":", 2)
  if (type === "pipeline") return "Pipeline performance"
  if (type === "step") return "Step performance"
  return type === "finding" && Object.hasOwn(findingTitles, kind)
    ? findingTitles[kind as keyof typeof findingTitles].title : "Investigation"
}

export const resources = ["cpuUs", "peakMemoryBytes", "throttledUs", "readBytes", "writtenBytes"] as const
export const perspectives = {
  Timing: ["count", "success", "p50Us", "p95Us", "p95QueueUs", "executionUs"],
  Reliability: ["count", "success", "firstPass", "failed", "retries", "retryTimeUs"],
  Efficiency: ["count", "executionUs", "peakMemoryBytes", "cacheHits", "cacheMisses", "cache"],
  Resources: ["count", "success", ...resources],
} as const
export type Perspective = keyof typeof perspectives
export type Field = typeof perspectives[Perspective][number] | "queueUs" | "criticalRate" | "p99Us"
  | "passed" | "canceled" | "blocked" | "recoveries" | "preemptions"
export type Column = "name" | "change" | Field
type TableRow = Row & { group: string }

// Step timing uses measured calls; pipeline timing uses whole runs.
export function fields(view: Perspective, steps: boolean): { main: readonly Field[]; extra: Field[] } {
  if (view === "Timing") return steps
    ? { main: ["count", "success", "p50Us", "p95Us", "p95QueueUs", "criticalRate"], extra: ["p99Us", "queueUs", "executionUs"] }
    : { main: perspectives.Timing, extra: ["p99Us", "queueUs"] }
  const extra: Field[] = []
  if (view === "Reliability") {
    extra.push("passed", "canceled")
    if (steps) extra.push("blocked")
    extra.push("recoveries", "preemptions")
  }
  return { main: perspectives[view], extra }
}

export function perspective(view: string | null, metric: MetricKey) {
  if (view === "Timing" || view === "Efficiency" || view === "Reliability" || view === "Resources") return view
  if (metric === "success" || metric === "firstPass") return "Reliability"
  return metric === "cache" ? "Efficiency" : "Timing"
}

export function tableOrder(sort: string | null, columns: readonly Column[], view: Perspective, metric: MetricKey) {
  const field = sort?.replace(/^-/, "")
  if (sort && (field === "name" || columns.some(c => c === field))) return sort
  if (view === "Reliability") return metric === "firstPass" ? "firstPass" : "success"
  if (view === "Efficiency") return "cache"
  if (view === "Resources") return "-peakMemoryBytes"
  if (metric === "execution" && columns.includes("executionUs")) return "-executionUs"
  if (metric === "queue" && columns.includes("p95QueueUs")) return "-p95QueueUs"
  return metric === "median" ? "-p50Us" : metric === "runs" ? "-count" : "-p95Us"
}

export function value(s: Stats, c: Field) {
  if (c === "success") return rate(s)
  if (c === "firstPass") return firstPass(s)
  if (c === "cache") return cacheRate(s)
  if (c === "criticalRate") return s.criticalRate == null ? undefined : 100 * s.criticalRate
  return s[c]
}

export const isRate = (c: Field) => c === "success" || c === "firstPass" || c === "cache" || c === "criticalRate"

// Rates change in percentage points. A zero rate is meaningful; a relative
// change from a zero duration or count is undefined.
export function change(r: Row, field: Field) {
  if (!r.previous) return
  const now = value(r, field), before = value(r.previous, field)
  if (now == null || before == null) return
  if (isRate(field)) return now - before
  if (before) return 100 * (now - before) / before
}

export function rank<T extends TableRow>(rows: T[], order: string, field: Field = "p95Us") {
  const direction = order.startsWith("-") ? -1 : 1
  const column = order.replace(/^-/, "") as Column
  const byName = (a: T, b: T) =>
    (a.name ?? a.pipeline).localeCompare(b.name ?? b.pipeline) || a.group.localeCompare(b.group)
  if (column === "name") return [...rows].sort((a, b) => direction * byName(a, b))
  const read = (r: T) => column === "change" ? change(r, field) : value(r, column)
  return [...rows].sort((a, b) => {
    const x = read(a), y = read(b)
    if (x == null && y != null) return 1
    if (y == null && x != null) return -1
    return direction * ((x ?? 0) - (y ?? 0)) || byName(a, b)
  })
}

const pageSize = 8

export function tablePage<T extends TableRow>(rows: T[], search: string, requested: string | null) {
  const terms = search.trim().toLowerCase().split(/\s+/)
  const matching = terms[0] ? rows.filter(r => {
    const name = (r.name == null ? r.group : `${r.group}/${r.name}`).toLowerCase()
    return terms.every(t => name.includes(t))
  }) : rows
  const pages = Math.max(1, Math.ceil(matching.length / pageSize))
  const n = Number(requested)
  const page = Number.isSafeInteger(n) && n > 0 ? Math.min(n, pages) : 1
  const start = (page - 1) * pageSize
  return { page, pages, total: matching.length, start, visible: matching.slice(start, start + pageSize) }
}

// Each position represents one run, including runs without measurements.
// Break the line at gaps and draw an isolated measurement as a short stroke.
export function spark(values: (number | undefined)[]) {
  const measured = values.filter(v => v != null)
  if (!measured.length) return
  const min = Math.min(...measured), max = Math.max(...measured)
  const x = (i: number) => values.length === 1 ? 40 : 2 + i * 76 / (values.length - 1)
  const nearest = (fraction: number) => Math.round((80 * fraction - 2) / 76 * (values.length - 1))
  const y = (v: number) => max === min ? 11 : 19 - (v - min) * 16 / (max - min)
  const path = values.map((v, i) => {
    if (v == null) return ""
    if (values[i - 1] == null && values[i + 1] == null) return `M${x(i) - 1},${y(v)}h2`
    return `${values[i - 1] == null ? "M" : "L"}${x(i)},${y(v)}`
  }).join("")
  return { path, min, max, count: measured.length, x, y, nearest }
}
