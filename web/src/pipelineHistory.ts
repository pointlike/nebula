import type { Run, RunState } from "./model"

export const historySize = 12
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
    if (!r.project || !r.pipeline) continue
    const list = rows.get(`${r.project}/${r.pipeline}`)
    // Children inherit the parent scope in the global feed (engine.IsChildID).
    if (!list || list.length === historySize || r.source === "child" || /^child-[0-9a-f]{64}$/.test(r.id)) continue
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
