import type { Draft, Point, SimulationReport, TraceEvent } from "../simulation.ts"
import { recovery } from "./analysis.ts"
import { clock, parseUs } from "./time.ts"

type Activity = { atUs: number; count: number; command?: TraceEvent }
export type Lane = { id: string; pool: string; changes: Activity[] }
export type View = { start: number; end: number }

// Axis labels only need enough precision to distinguish ticks. Individual
// events and paused cursor positions retain the full wire timestamp.
export function stamp(us: number, span?: number) {
  const places = span == null ? (us % 1000 ? 6 : us % 1e6 ? 3 : 0)
    : span >= 10e6 ? 0 : span >= 10000 ? 3 : 6
  return clock(us) + (places ? `.${String(us % 1e6).padStart(6, "0").slice(0, places)}` : "")
}

function lastAt(length: number, before: (i: number) => boolean) {
  let lo = 0, hi = length
  while (lo < hi) {
    const mid = (lo + hi) >> 1
    if (before(mid)) lo = mid + 1
    else hi = mid
  }
  return lo - 1
}

// Times are right-continuous: all grants at the cursor instant have happened.
export function indexAt(rows: { atUs: number }[], us: number) {
  return lastAt(rows.length, i => rows[i].atUs <= us)
}

const fields = ["run", "agent", "step", "type"] as const
export type EventFilter = Partial<Record<typeof fields[number], string>>

// Built only when the trace is expanded. Keep original indices: timestamps
// alone cannot identify transitions within a single scheduling pass.
export function eventIndex(trace: TraceEvent[]) {
  const by: Record<keyof EventFilter, Map<string, number[]>> = {
    run: new Map(), agent: new Map(), step: new Map(), type: new Map(),
  }
  const all = trace.map((e, i) => {
    for (const key of fields) {
      if (e[key] == null) continue
      const value = String(e[key])
      const rows = by[key].get(value)
      if (rows) rows.push(i)
      else by[key].set(value, [i])
    }
    return i
  })

  function match(filter: EventFilter) {
    const active = fields.filter(key => filter[key])
    let rows = all
    for (const key of active) {
      const ids = by[key].get(filter[key]!)
      if (!ids) return []
      if (ids.length < rows.length) rows = ids
    }
    return active.length < 2 ? rows : rows.filter(i => active.every(key => trace[i][key]?.toString() === filter[key]))
  }
  return { by, match }
}

export const eventLimit = 7

export function eventWindow(trace: TraceEvent[], ids: number[], us: number, selected?: number) {
  const i = lastAt(ids.length, i => selected == null ? trace[ids[i]].atUs <= us : ids[i] <= selected)
  const current = trace[ids[i]]?.atUs === us && (selected == null || selected === ids[i])
  const start = Math.max(0, Math.min(ids.length - eventLimit, i - Math.floor(eventLimit / 2)))
  return { start, current: current ? ids[i] : undefined, previous: ids[i - Number(current)], next: ids[i + 1] }
}

export function filterLanes(lanes: Lane[], text: string) {
  const q = text.trim().toLowerCase()
  return q ? lanes.filter(lane => lane.id.toLowerCase().includes(q) || lane.pool.toLowerCase().includes(q)) : lanes
}

function recorded(report: SimulationReport) {
  const { candidate: result, durationUs } = report
  const trace = result.trace ?? []
  // The trace limit can split a batch of simultaneous events. At the cutoff
  // itself trust only a settled sample, and leave the gap before it blank.
  const cutoff = !trace.length ? 0 : result.truncated ? trace.at(-1)!.atUs : Infinity
  const agents = new Map<string, Lane & { active?: Set<TraceEvent> }>()
  const runs = new Map<number, Map<number, TraceEvent>>()
  const waiting = new Map<number, number>()
  function agent(id: string, pool = "") {
    if (!agents.has(id)) agents.set(id, { id, pool, changes: [] })
    return agents.get(id)!
  }
  if (cutoff) for (const { id, pool } of result.agents ?? []) agent(id, pool)

  function update(command: TraceEvent, atUs: number, start: boolean) {
    const lane = agent(command.agent!)
    const { changes } = lane
    const active = lane.active ??= new Set()
    if (start) active.add(command)
    else active.delete(command)
    if (changes.at(-1)?.atUs === atUs) changes.pop()
    changes.push({ atUs, count: active.size, command: active.values().next().value })
  }

  function apply(e: TraceEvent) {
    if (!e.run) return e
    const run = runs.get(e.run)
    if (e.type === "queued") {
      waiting.set(e.run, (waiting.get(e.run) ?? 0) + 1)
    } else if (e.type === "started" && e.agent && e.invocation) {
      const n = waiting.get(e.run) ?? 0
      if (n > 1) waiting.set(e.run, n - 1)
      else waiting.delete(e.run)
      if (!run) runs.set(e.run, new Map())
      runs.get(e.run)!.set(e.invocation, e)
      update(e, e.atUs, true)
    } else if (e.type === "aborted") {
      // Go records "aborted" before removing sibling commands and queue
      // entries. During an outage "finished" can arrive much later.
      const queued = e.queued - (waiting.get(e.run) ?? 0)
      if (run) for (const c of run.values()) update(c, e.atUs, false)
      waiting.delete(e.run)
      runs.delete(e.run)
      return { running: e.running - (run?.size ?? 0), queued }
    } else if (run && e.invocation && (e.type === "pending" || e.type === "completed")) {
      // A pending receipt already stopped using the machine. Its later
      // "completed" is only an acknowledgement.
      const c = run.get(e.invocation)
      if (c) update(c, e.atUs, false)
      run.delete(e.invocation)
      if (!run.size) runs.delete(e.run)
    }
    return e
  }

  const points: (Point & { completed: number })[] = []
  let completed = 0, first = Infinity, last = 0
  if (trace[0]?.atUs > 0) points.push({ atUs: 0, running: 0, queued: 0, completed })
  for (let i = 0; i < trace.length; i++) {
    const p = trace[i]
    if (p.atUs >= cutoff) break
    if (p.run) {
      first = Math.min(first, p.atUs)
      last = p.atUs
    }
    if (p.type === "finished") completed++
    const { running, queued } = apply(p)
    if (p.atUs !== trace[i + 1]?.atUs) points.push({ atUs: p.atUs, running, queued, completed })
  }
  for (const p of result.series ?? []) if (p.atUs >= cutoff) points.push(p)

  // Fleet snapshots and controls can be days away from the captured runs.
  // A run still in progress at the horizon isn't a trailing idle interval.
  if (result.truncated) last = cutoff
  else if (result.unfinished) last = durationUs
  const work = last > first && last - first < durationUs * .9 ? { start: first, end: last } : undefined

  // An alphabetical page of idle replicas shouldn't hide all the work.
  const used: Lane[] = [], idle: Lane[] = []
  for (const { id, pool, changes } of agents.values()) {
    const group = changes.some(c => c.count) ? used : idle
    group.push({ id, pool, changes })
  }
  return { trace, points, cutoff, work, lanes: used.concat(idle) }
}

export function timeline(report: SimulationReport, draft: Draft) {
  const { durationUs } = report
  const data = recorded(report)
  const { points, cutoff } = data
  let peak = points[0], max = 1
  for (const p of points) {
    max = Math.max(max, p.queued, p.running)
    if (p.queued > peak.queued || !peak.queued && p.running > peak.running) peak = p
  }
  const faults = draft.faults
    .filter(f => f.type !== "failure" && f.type !== "timeout" || f.value > 0)
    .map(f => {
      const start = parseUs(f.at)
      const until = start + (parseUs(f.duration) || Infinity)
      const label = `${f.type[0].toUpperCase()}${f.type.slice(1)} ${f.target}`.trim()
      return { ...f, start, end: Math.min(durationUs, until), until, label }
    })
    .filter(f => f.start <= durationUs).sort((a, b) => a.start - b.start)

  function read(us: number) {
    const p = points[indexAt(points, us)]
    return us >= cutoff && p?.atUs < cutoff ? undefined : p
  }
  function activity(lane: Lane, us: number): Activity | undefined {
    if (us < cutoff) return lane.changes[indexAt(lane.changes, us)]
  }
  function targets(lane: Lane) {
    return (f: Draft["faults"][number]) =>
      f.scope === "agent" && f.target === lane.id || f.scope === "pool" && f.target === lane.pool
  }
  return {
    ...data, read, activity, peak, max, faults, targets, recovery: recovery(report, draft.faults)?.recoveredAt,
  }
}

export function viewport(total: number, width: number, center: number): View {
  const span = Math.min(total, Math.max(1, Math.round(width)))
  const start = Math.max(0, Math.min(total - span, Math.round(center - span / 2)))
  return { start, end: start + span }
}

export function position({ start, end }: View, us: number) {
  if (end === start) return 0
  return Math.max(0, Math.min(100, (us - start) * 100 / (end - start)))
}

// One filled path per agent, merging adjacent busy intervals. Busy is
// deliberately binary: the trace doesn't give the agent's slot capacity.
export function busy(lane: Lane, view: View, cutoff: number) {
  const { changes } = lane
  const end = Math.min(view.end, cutoff)
  if (end <= view.start) return ""
  let path = "", from: number | undefined
  for (let i = Math.max(0, indexAt(changes, view.start)); i < changes.length; i++) {
    const c = changes[i]
    if (c.atUs >= end) break
    if (c.count) from ??= position(view, c.atUs)
    else if (from != null) {
      path += `M${from} 0H${position(view, c.atUs)}V1H${from}Z`
      from = undefined
    }
  }
  if (from != null) path += `M${from} 0H${position(view, end)}V1H${from}Z`
  return path
}

// Integrate the time spent at each level, not the number of events there.
// Retain extrema over each half-open interval for the shaded range.
export function buckets(points: Point[], view: View, width: number) {
  const rows = []
  let i = indexAt(points, view.start)
  for (let atUs = view.start; atUs < view.end; atUs += width) {
    const end = Math.min(atUs + width, view.end)
    let queued = 0, running = 0
    let minQueued = Infinity, minRunning = Infinity, maxQueued = 0, maxRunning = 0
    for (let t = atUs; t < end;) {
      const p = points[i], to = Math.min(points[i + 1]?.atUs ?? end, end)
      const dt = to - t
      queued += dt * p.queued
      running += dt * p.running
      minQueued = Math.min(minQueued, p.queued)
      maxQueued = Math.max(maxQueued, p.queued)
      minRunning = Math.min(minRunning, p.running)
      maxRunning = Math.max(maxRunning, p.running)
      t = to
      if (t === points[i + 1]?.atUs) i++
    }
    rows.push({
      atUs, running: running / (end - atUs), queued: queued / (end - atUs),
      min: { running: minRunning, queued: minQueued }, max: { running: maxRunning, queued: maxQueued },
    })
  }
  return rows
}

export function chart(points: Point[], view: View, cutoff: number, exact: boolean, max?: number) {
  const { start, end } = view
  const first = Math.max(0, indexAt(points, start))
  const skipGap = start >= cutoff && points[first]?.atUs < cutoff
  const visible = points.slice(skipGap ? first + 1 : first, indexAt(points, end) + 1)
  const traced = visible.filter(p => p.atUs < cutoff)
  const samples = visible.filter(p => p.atUs >= cutoff)
  const top = max ?? points.reduce((n, p) => Math.max(n, p.running, p.queued), 1)
  const unit = 10 ** Math.max(0, Math.floor(Math.log10(top / 4)))
  const step = Math.ceil(top / 4 / unit) * unit
  const ticks = Array.from({ length: Math.ceil(top / step) + 1 }, (_, i) => i * step).reverse()
  const y = (v: number) => 100 - 100 * v / ticks[0]
  const until = Math.min(end, cutoff)
  const interval = traced.length > 120 ? Math.ceil((until - start) / 60) : 0
  const averaged = !exact && interval ? buckets(traced, { start, end: until }, interval) : undefined
  const x = (us: number) => +position(view, us).toFixed(4)

  function layer(key: "running" | "queued") {
    function line(rows: Point[], end: number) {
      if (!rows.length) return ""
      let path = `M${x(rows[0].atUs)} ${y(rows[0][key])}`
      for (let i = 1; i < rows.length; i++) {
        if (rows[i][key] !== rows[i - 1][key]) path += `H${x(rows[i].atUs)}V${y(rows[i][key])}`
      }
      return path + `H${x(end)}`
    }
    const stroke = line(averaged ?? traced, until)
    let range = ""
    averaged?.forEach(p => {
      const left = x(p.atUs), right = x(Math.min(until, p.atUs + interval))
      range += `M${left} ${y(p.max[key])}H${right}V${y(p.min[key])}H${left}Z`
    })
    return { key, stroke, range, area: stroke && `${stroke}V100H0Z`, samples: line(samples, end) }
  }
  return { ticks, interval, y, layers: [layer("running"), layer("queued")] }
}
