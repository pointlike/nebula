import type { Cursor } from "./history"
import type { Run } from "./model"
import { filterRuns, type RunCriteria } from "./navRoutes.ts"

export type Filters = RunCriteria & { phase: string }
export const advanced = { pipeline: "", source: "", range: "", revision: "" }
export const empty: Filters = { q: "", phase: "", ...advanced }
export const captions = {
  q: "Search", pipeline: "Pipeline", source: "Trigger", range: "Started", revision: "Revision",
} satisfies Record<keyof RunCriteria, string>
export const criteria = Object.keys(captions) as (keyof RunCriteria)[]
export const sources = ["manual", "schedule", "pipeline", "submission", "trigger", "child"] satisfies Run["source"][]
export const ranges = [
  { id: "1h", label: "Last hour", hours: 1 },
  { id: "6h", label: "Last 6 hours", hours: 6 },
  { id: "24h", label: "Last 24 hours", hours: 24 },
  { id: "7d", label: "Last 7 days", hours: 168 },
]

export function historyFilters(hash: string, project: string | undefined, phase: string): Filters {
  const params = new URLSearchParams(hash.split("?", 2)[1])
  const source = params.get("source")
  const range = params.get("range")
  const pipeline = params.get("pipeline") || ""
  // In All projects the selected option is qualified. Removing it must
  // restore the entire workspace, without leaving an implicit project filter.
  const valid = project ? !pipeline.includes("/") : /^[^/]+\/[^/]+$/.test(pipeline)
  return {
    phase, q: params.get("q") || "", pipeline: valid ? pipeline : "",
    source: sources.find(s => s === source) || "",
    range: ranges.find(r => r.id === range)?.id || "",
    revision: params.get("revision") || "",
  }
}

export function historyParams(f: Filters, project: string | undefined, since: number | undefined, cursor: URLSearchParams) {
  const q = new URLSearchParams(cursor)
  if (f.pipeline) {
    const [scope, name] = project ? [project, f.pipeline] : f.pipeline.split("/")
    project = scope
    q.set("pipeline", name)
  }
  filterRuns(q, project, f.phase)
  if (f.q.trim()) q.set("q", f.q.trim().replace(/^#(?=.)/, "").replace(/\s*\/\s*/g, "/"))
  if (f.revision.trim()) q.set("revision", f.revision.trim())
  if (f.source) q.set("source", f.source)
  if (since !== undefined) q.set("since", String(since))
  // No params means the shared, already-open first page. Explicit history
  // semantics include children even for a single catalog pipeline.
  if (q.size) q.set("history", "1")
  return q
}

export type HistoryPage = {
  params: URLSearchParams; filters: Filters; project?: string; atStart: boolean; statusChange: boolean
}

// Compare consecutive requests, including ones superseded before their first
// snapshot. A status change resets paging; paging alone never retains rows.
export function historyPage(filters: Filters, project: string | undefined, since: number | undefined,
  cursor: URLSearchParams, previous?: HistoryPage): HistoryPage {
  const params = historyParams(filters, project, since, cursor)
  const statusChange = !!previous && previous.project === project && previous.filters.phase !== filters.phase &&
    previous.params.get("since") === params.get("since") && criteria.every(k => previous.filters[k] === filters[k])
  return { params, filters, project, atStart: !cursor.size, statusChange }
}

export const quick = ["all", "active", "failed", "waiting"] as const
export type Counts = Partial<Record<typeof quick[number], number>>

// Only a complete first page can answer counts locally. Active is a
// lifecycle predicate, whereas Waiting includes scheduler-imposed waits.
export function historyCounts(runs: Run[], phase: string, totals?: Counts): Counts {
  if (phase === "failed" || phase === "waiting") return { ...totals, [phase]: runs.length }
  if (phase && phase !== "active") return totals ?? {}
  let active = 0, failed = 0, waiting = 0
  for (const r of runs) {
    if (r.status === "running" || r.status === "waiting") active++
    if (r.status === "failed") failed++
    if ((r.phase ?? r.status) === "waiting") waiting++
  }
  return phase ? { ...totals, active, waiting } : { all: runs.length, active, failed, waiting }
}

export type HistoryWindow = { rows: Run[]; next?: Cursor; incoming?: string }

// Hold at most one page of reconciled row references while scrolled.
// Capture its cursor by value: the store can reuse the next object when
// the incoming head displaces the last row in the live window.
export function historyWindow(runs: Run[], next?: Cursor, held?: HistoryWindow): HistoryWindow {
  const first = runs[0], previous = held?.rows[0]
  if (held && previous && first && first.id !== previous.id) {
    const index = runs.findIndex(r => r.id === previous.id)
    if (index > 0) {
      const incoming = index === 1 ? "1 new run" : `${index} new runs`
      const rows = runs.slice(index)
      // Keep live changes, including rows leaving a phase filter. Only
      // retain the tail that was displaced past the new page boundary.
      const edge = next ? held.rows.findIndex(r => r.id === next.id) : -1
      if (edge >= 0) {
        const tail = held.rows.slice(edge + 1)
        if (rows.length + tail.length <= runs.length) return { rows: rows.concat(tail), next: held.next, incoming }
      }
      return { rows, next: next && { ...next }, incoming }
    }
    // A burst can replace every row. The count is then unknowable.
    const at = previous.startedAt ?? 0
    if (next && (next.startedAt > at || next.startedAt === at && next.id > previous.id)) {
      return { ...held, incoming: "Show latest" }
    }
  }
  return { rows: runs.slice(), next: next && { ...next } }
}

export function compactID(id: string) {
  if (id.length <= 12) return id
  // The coordinator's "run-" prefix doesn't help distinguish adjacent runs.
  if (/^run-[a-z0-9]{12}$/.test(id)) return id.slice(-6)
  const chars = Array.from(id)
  return chars.length <= 12 ? id : `${chars.slice(0, 4).join("")}…${chars.slice(-6).join("")}`
}
