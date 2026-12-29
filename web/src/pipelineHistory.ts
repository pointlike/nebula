import type { Run, RunState } from "./model"
import type { Cursor } from "./history"

export const historySize = 12
export const pageSize = 50
export type RecentRun = Pick<Run, "id" | "startedAt" | "endedAt"> & RunState
export type Batch = { known: Set<string>; rows: Map<string, RecentRun[]> }
export type RecentPage = {
  head?: string; more: boolean; generation: number; batch?: Batch
  rows: Map<string, RecentRun[]>; missing: Set<string>; pending: string[]
}

// Same newest-first cursor as the shell and the catalog query.
function newest(a: RecentRun, b: RecentRun) {
  return (b.startedAt || 0) - (a.startedAt || 0) || (a.id < b.id ? 1 : a.id > b.id ? -1 : 0)
}

// Children inherit the parent scope in the global feed (engine.IsChildID).
function launchKey(r: Run) {
  if (r.project && r.pipeline && !r.diagnostic && r.source !== "child" && !/^child-[0-9a-f]{64}$/.test(r.id)) {
    return `${r.project}/${r.pipeline}`
  }
}

export type Continuation = { before: Cursor; runs: Run[]; next?: Cursor }
export type Activity = { head?: string; project: string; more: boolean; keys: Set<string>; next?: Cursor; pages: number }

// Each first occurrence in the newest-first feed establishes a pipeline's
// rank, even when older history hasn't been read. Keep just those keys, not
// the pages of run summaries. A disjoint live window invalidates the cursor.
export function activityWindow(feed: Run[], more: boolean, project: string, previous?: Activity, older?: Continuation): Activity {
  const keys = new Set<string>()
  function append(runs: Run[]) {
    for (const r of runs) {
      const key = launchKey(r)
      if (key && (!project || r.project === project)) keys.add(key)
    }
  }
  append(feed)
  let next: Cursor | undefined
  let pages = 0
  if (more && feed.length) {
    if (previous?.more && previous.project === project && feed.some(r => r.id === previous.head)) {
      for (const key of previous.keys) keys.add(key)
      next = previous.next
      pages = previous.pages
    } else {
      const tail = feed[feed.length - 1]
      next = { startedAt: tail.startedAt || 0, id: tail.id }
    }
    if (next && older?.before === next) {
      append(older.runs)
      next = older.next
      pages++
    }
  }
  return { head: feed[0]?.id, project, more, keys, next, pages }
}

export function pageStart(offset: number, total: number) {
  return Math.min(offset, Math.max(0, Math.ceil(total / pageSize) - 1) * pageSize)
}

// Candidates are already in name order. Name needs only the visible strips;
// duration and phase need the latest run of every candidate before paging.
// For activity prefer the run cursor over fetching a large catalog. On a
// small, very busy project, bounded key lookups beat scanning a long journal.
export function catalogWindow(names: Map<string, unknown>, order: string, phase: string, offset: number, activity: Activity) {
  const start = pageStart(offset, names.size)
  const end = Math.min(start + pageSize, names.size)
  if (!phase && (order === "name" || names.size < 2)) return { keys: [...names.keys()].slice(start, end) }
  if (!phase && order === "activity") {
    const ranked = new Set<string>()
    for (const key of activity.keys) {
      if (names.has(key)) ranked.add(key)
      if (ranked.size === end) break
    }
    if (!activity.next || ranked.size === end) {
      // Only after exhausting history can we fill the tail with never-run pipelines.
      if (ranked.size < end) for (const key of names.keys()) {
        ranked.add(key)
        if (ranked.size === end) break
      }
      return { keys: [...ranked].slice(start) }
    }
    // Continue only if earlier reads found at least one catalog page each.
    // Otherwise keep the complete set of strips across page changes.
    if (names.size > pageSize * 2 && activity.pages * pageSize <= ranked.size) return { keys: [], before: activity.next }
  }
  return { keys: [...names.keys()], global: true }
}

function runtime(run: RecentRun | undefined, now: number) {
  if (!run?.startedAt) return -1
  const end = run.endedAt || (run.status === "running" || run.status === "waiting" ? now : undefined)
  return end ? Math.max(0, end - run.startedAt) : -1
}

export function rankPipelines(keys: string[], page: RecentPage, order: string, phase: string, now: number) {
  const latest = (k: string) => page.rows.get(k)?.[0]
  if (keys.some(k => !page.rows.has(k) || (page.missing.has(k) && !latest(k)))) return
  const rows = keys.filter(k => {
    const run = latest(k)
    return !phase || (run?.phase ?? run?.status ?? "none") === phase
  })
  if (order === "name") return rows
  return rows.sort((a, b) => {
    const x = latest(a), y = latest(b)
    if (order === "duration") return runtime(y, now) - runtime(x, now)
    return x && y ? newest(x, y) : Number(!!y) - Number(!!x)
  })
}

// The endpoint accepts at most 50 keys. Long project and pipeline IDs can
// hit an 8 KiB request-line limit first.
export function* recentBatches(keys: string[]) {
  let params = new URLSearchParams()
  let length = 0
  for (const key of keys) {
    // IDs are URL-safe ASCII except for the one encoded slash.
    const size = key.length + 7
    if (params.size === pageSize || length + size > 8000) {
      yield params
      params = new URLSearchParams()
      length = 0
    }
    params.append("key", key)
    length += size
  }
  if (params.size) yield params
}

function combine(old: RecentRun[], live: RecentRun[], response?: RecentRun[], known?: Set<string>) {
  if (!response && !live.length) return old
  const runs = new Map(response?.map(r => [r.id, r]))
  for (const run of old) {
    // Replace old results on refresh, but retain launches observed while
    // the request was in flight, even if they've already left the feed.
    if (response && known?.has(run.id) && !runs.has(run.id)) continue
    if (run.endedAt || !runs.has(run.id)) runs.set(run.id, run)
  }
  for (const run of live) {
    // The response can race a completion in either direction.
    if (!runs.get(run.id)?.endedAt) runs.set(run.id, run)
  }
  return [...runs.values()].sort(newest).slice(0, historySize)
}

// Retain a strip across consecutive snapshots, including runs that have just
// fallen off the shell's first page. Losing the previous head means a burst
// may have hidden *new* launches, even for an otherwise quiet pipeline.
export function recentPage(keys: string[], feed: Run[], more: boolean, previous?: RecentPage, batch?: Batch): RecentPage {
  const ids = new Set(feed.map(r => r.id))
  const gap = previous?.head && !ids.has(previous.head)
  const generation = (previous?.generation || 0) + (gap ? 1 : 0)
  const rows = new Map(keys.map(k => [k, [] as RecentRun[]]))
  const missing = new Set<string>(), pending: string[] = []
  for (const r of feed) {
    const key = launchKey(r)
    const list = key && rows.get(key)
    if (!list || list.length === historySize) continue
    // Snapshot only the fields we display. Logs and heartbeats don't change a strip.
    const { id, startedAt, endedAt, status, phase, reason, executing, queued, wakeAt } = r
    list.push({ id, startedAt, endedAt, status, phase, reason, executing, queued, wakeAt })
  }
  if (more) for (const [k, live] of rows) {
    if (live.length === historySize) continue
    const old = gap ? undefined : previous?.rows.get(k)
    const result = batch !== previous?.batch ? batch?.rows.get(k) : undefined
    const runs = combine(old || [], live, result, batch?.known)
    rows.set(k, runs)
    // watchRuns hides its cursor while reconnecting after leaving a pinned
    // run. That interim snapshot doesn't establish coverage of older rows.
    if (!result && runs.length < historySize && (!old || !previous?.more || previous.missing.has(k))) missing.add(k)
    if (runs.some(r => !ids.has(r.id) && !r.endedAt && ["running", "waiting", "interrupted"].includes(r.status))) pending.push(k)
  }
  return { head: feed[0]?.id, more, generation, rows, batch, missing, pending }
}
