import type { Identity } from "../catalog"
import type { Finding, MetricKey, Overview, Row } from "./types"

// The route encodes the whole selector again as a query value. Keep its fields
// distinct even for nested step names, literal percent escapes and colons.
const identity = (pipe: Identity, name: string) =>
  [pipe.project, pipe.pipeline, name].map(encodeURIComponent).join(":")
export const stepId = (pipe: Identity, name: string) => `step:${identity(pipe, name)}`
export const findingId = (f: Finding) => `finding:${f.kind}:${identity(f, f.name ?? "")}`

export function performanceItem(report: Overview, inspect: string | null) {
  if (inspect?.startsWith("step:")) return report.steps.find(r => r.name != null && stepId(r, r.name) === inspect)
  if (inspect?.startsWith("finding:")) return report.findings.find(f => findingId(f) === inspect)
}

export const perspectives = {
  Summary: ["p95Us"],
  Timing: ["p50Us", "p95Us", "p99Us", "queueUs", "executionUs"],
  Reliability: ["passed", "failed", "canceled", "blocked", "retries", "recoveries", "preemptions"],
  Resources: ["cpuUs", "peakMemoryBytes", "throttledUs", "readBytes", "writtenBytes"],
} as const
export type Perspective = keyof typeof perspectives
export type Column = "name" | "success" | "count" | typeof perspectives[Perspective][number]
type TableRow = Row & { group: string; success?: number }

export function tableOrder(sort: string | null, columns: Column[], view: Perspective, metric: MetricKey) {
  const field = sort?.replace(/^-/, "")
  if (sort && (field === "name" || columns.some(c => c === field))) return sort
  if (view === "Reliability") return "success"
  if (view === "Summary") return metric === "success" ? "success" : metric === "duration" ? "-p95Us" : "-count"
  if (view === "Resources") return "-peakMemoryBytes"
  return metric === "execution" ? "-executionUs" : metric === "runs" ? "-count" : "-p95Us"
}

export function rank(rows: TableRow[], order: string) {
  const direction = order.startsWith("-") ? -1 : 1
  const column = order.replace(/^-/, "") as Column
  const byName = (a: TableRow, b: TableRow) =>
    (a.name ?? a.group).localeCompare(b.name ?? b.group) || a.group.localeCompare(b.group)
  if (column === "name") return [...rows].sort((a, b) => direction * byName(a, b))
  return [...rows].sort((a, b) => {
    const x = a[column], y = b[column]
    if (x == null && y != null) return 1
    if (y == null && x != null) return -1
    return direction * ((x ?? 0) - (y ?? 0)) || byName(a, b)
  })
}

const pageSize = 8

export function tablePage(rows: TableRow[], search: string, requested: string | null) {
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
  const path = values.map((v, i) => {
    if (v == null) return ""
    const x = values.length === 1 ? 40 : 2 + i * 76 / (values.length - 1)
    const y = max === min ? 11 : 19 - (v - min) * 16 / (max - min)
    if (values[i - 1] == null && values[i + 1] == null) return `M${x - 1},${y}h2`
    return `${values[i - 1] == null ? "M" : "L"}${x},${y}`
  }).join("")
  return { path, min, max, count: measured.length }
}
