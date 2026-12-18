import type { Queue, Work } from "./types"

// Inventory never fetches the ready list. Queue totals also include offers
// that have reserved an agent slot but haven't started executing yet.
export function queueTotals(queues: Queue[]) {
  let running = 0, queued = 0, paused = 0, backlogged = 0, peak = 1
  let oldest: Queue | undefined
  for (const q of queues) {
    running += q.running
    queued += q.waiting
    if (q.paused) paused++
    if (q.waiting) backlogged++
    peak = Math.max(peak, q.running + q.waiting)
    if (q.oldestAt && (!oldest?.oldestAt || q.oldestAt < oldest.oldestAt)) oldest = q
  }
  return { running, queued, paused, backlogged, peak, oldest }
}

export function blockers(ready: Work[]) {
  const groups = new Map<string, { reason: string; first: Work; count: number }>()
  for (const w of ready) {
    const reason = w.reason || "Awaiting placement"
    const group = groups.get(reason)
    if (group) group.count++
    else groups.set(reason, { reason, first: w, count: 1 })
  }
  return [...groups.values()].sort((a, b) => b.count - a.count)
}

// Only keep a few inspector links per row. Preemption eligibility depends
// on *all* leases, including those outside the displayed sample.
export function runSteps(active: Work[], ready: Work[]) {
  const groups = new Map<string, { steps: Work[]; preemptible: boolean; count: number }>()
  for (const list of [active, ready]) {
    for (const w of list) {
      let group = groups.get(w.run)
      if (!group) {
        group = { steps: [], preemptible: false, count: 0 }
        groups.set(w.run, group)
      }
      if (group.steps.length < 3) group.steps.push(w)
      if (w.preemptible) group.preemptible = true
      group.count++
    }
  }
  return groups
}
