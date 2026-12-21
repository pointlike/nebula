import type { Identity } from "../catalog"
import type { Overview, Page, Stats, Window } from "./types"

const hour = 3600e6
export const periods = [
  ["1h", "Last hour", 1], ["6h", "Last 6 hours", 6], ["24h", "Last 24 hours", 24],
  ["7d", "Last 7 days", 168], ["30d", "Last 30 days", 720], ["90d", "Last 90 days", 2160], ["1y", "Last year", 8760],
] as const
export const validRange = ({ from, to }: Window) => Number.isSafeInteger(from) && Number.isSafeInteger(to)
  && from >= 0 && from < to && to - from <= 366 * 24 * hour

export function range(q: URLSearchParams, now: number) {
  const from = Number(q.get("from")), to = Number(q.get("to"))
  if (q.has("from") && validRange({ from, to })) return { from, to, preset: "custom" }
  const [preset, , hours] = periods.find(([id]) => q.get("range") === id) || periods[3]
  return { from: now - hours * hour, to: now, preset }
}

export function route(hash: string, pipe?: Identity) {
  const [path, search] = hash.split("?")
  const tail = path.split("/")[1]
  const page: Page = !pipe && (tail === "run" || tail === "compare" || tail === "system") ? tail : "trends"
  const query = new URLSearchParams(search)
  if (pipe) {
    query.set("project", pipe.project)
    query.set("pipeline", pipe.pipeline)
  }
  function href(change: Record<string, string>, target = page) {
    const next = new URLSearchParams(query)
    if (target !== page) next.delete("inspect")
    if (target !== "run" || "inspect" in change || "id" in change) next.delete("attempt")
    if (target !== "run" || change.id && change.id !== query.get("id")) {
      for (const id of ["id", "tab", "stepView", "stepStatus", "series", "level", "field", "logSearch"]) next.delete(id)
    }
    // Keep a comparison through either side's analysis, but not when the
    // run picker takes the user to an unrelated run.
    const inPair = !change.id || change.id === query.get("first") || change.id === query.get("second")
    if (target !== "compare" && (target !== "run" || !inPair)) {
      for (const id of ["first", "second", "cmpMetric", "cmpFilter"]) next.delete(id)
    }
    const rescope = ["project", "pipeline", "range", "from", "to"].some(k => k in change)
    if (rescope) next.delete("interval")
    if (rescope || "interval" in change) {
      next.delete("start")
      next.delete("perfPage")
      next.delete("inspect")
    }
    if ("project" in change || "pipeline" in change) {
      for (const id of [...next.keys()]) if (id.startsWith("perf")) next.delete(id)
    }
    for (const [k,v] of Object.entries(change)) {
      if (v) next.set(k,v)
      else next.delete(k)
    }
    const inline = pipe && target === "trends" && !("project" in change || "pipeline" in change)
    if (inline) {
      next.delete("project")
      next.delete("pipeline")
    }
    const base = inline ? path : "@insights" + (target === "trends" ? "" : "/" + target)
    return "#" + base + (next.size ? "?" + next : "")
  }
  return { page, query, href }
}

export function reportURL(q: URLSearchParams, range: Window, mode: "recent" | "explore" | "previous") {
  const fields = new URLSearchParams({ from: String(range.from), to: String(range.to) })
  fields.set(mode === "recent" ? "recent" : "explore", "1")
  if (mode === "previous") fields.set("previous", "1")
  for (const key of ["project", "pipeline"]) if (q.get(key)) fields.set(key, q.get(key)!)
  return "/api/insights?" + fields
}

export type Response = Omit<Overview, "series"> & { series: (Stats & { at: number })[] }

// The URL can only select a server bucket. Never form a second query using
// arbitrary bounds, or rebuild the same report when all runs fit that bucket.
export function selectedInterval(q: URLSearchParams, report: Overview) {
  const key = q.get("interval")
  const index = Number(key)
  if (String(index) !== key || !Number.isInteger(index) || !report.series[index]) return
  const bucket = report.series[index]
  const url = bucket.count && bucket.count < report.totals.count ? reportURL(q, bucket, "explore") : ""
  return { index, bucket, url }
}

// The projection omits zero counters. Percentile zero, in contrast, is
// meaningful only when at least one duration was measured.
function stats<T extends Stats>(s: T, timed = s.count): T {
  const result = { ...s, recoveries: s.recoveries ?? 0, blocked: s.blocked ?? 0 }
  if (!timed) result.p50Us = result.p95Us = result.p99Us = undefined
  return result
}

export function normalize(data: Response): Overview {
  return {
    ...data, totals: stats(data.totals), previous: data.previous && stats(data.previous),
    series: data.series.map((s, i) => ({ ...stats(s), from: s.at, to: data.series[i + 1]?.at ?? data.to })),
    pipelines: (data.pipelines || []).map(s => stats(s)),
    steps: (data.steps || []).map(s => stats(s, s.timed)),
    recent: data.recent || [], findings: data.findings || [],
  }
}
