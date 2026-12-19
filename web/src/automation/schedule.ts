import { previewSchedule } from "../../../sdk/preview.ts"
import type { Schedule, Trigger } from "../trigger"

export const zone = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC"
export type Slot = { at: number; triggers: Trigger[] }
export const dayLimit = 300

// Coordinator timestamps and collision keys are Unix microseconds. Only cron
// (whole-minute slots) can safely make a round trip through JS Dates.
export function occurrences(schedule: Schedule & { nextAt?: number }, after: number, limit: number, until = Infinity) {
  const { cron, every, timezone, nextAt } = schedule
  const times: number[] = []
  if (every) {
    // Let the SDK validate and convert the duration. The stored nextAt is
    // itself a slot, even if polling has fallen behind by many intervals.
    const [tick] = previewSchedule({ spec: { kind: "interval", every } }, { from: new Date(0), count: 1 })
    const step = tick.getTime() * 1000
    const next = nextAt ?? after + step
    const first = next + Math.max(0, Math.floor((after - next) / step) + 1) * step
    for (let at = first; at <= until && times.length < limit; at += step) times.push(at)
    return times
  }

  const spec = { kind: "cron", cron, timezone }
  // Start small for sparse schedules, then amortize Intl lookups in batches.
  let cursor = Math.floor(after / 1000)
  let count = until === Infinity ? limit : Math.min(limit, 4)
  while (count) {
    for (const date of previewSchedule({ spec }, { from: new Date(cursor), count })) {
      cursor = date.getTime()
      if (cursor * 1000 > until) return times
      times.push(cursor * 1000)
    }
    count = Math.min(limit - times.length, count * 4)
  }
  return times
}

// Use civil dates in the browser's zone. Adjacent midnights can be less
// or more than 24 hours apart, and some zones skip midnight itself.
export function midnight(us: number, offset = 0) {
  const date = new Date(us / 1000)
  return new Date(date.getFullYear(), date.getMonth(), date.getDate() + offset).getTime() * 1000
}

function dayWindow(at: number, after: number) {
  const end = midnight(at, 1)
  let until = end - 1
  const groups = new Map<number, Trigger[][]>()
  const unavailable: Trigger[] = []
  const ordered = () => [...groups.keys()].sort((a, b) => a - b)

  function add(times: number[], members: Trigger[]) {
    for (const time of times) {
      const group = groups.get(time)
      if (group) group.push(members)
      else groups.set(time, [members])
    }
    // Bound workspace even for thousands of different sub-second phases.
    // Always include the cutoff instant so its collision group is complete.
    if (groups.size > 2 * dayLimit) {
      const keys = ordered()
      until = keys[dayLimit - 1]
      for (let i = dayLimit; i < keys.length; i++) groups.delete(keys[i])
    }
  }

  function finish() {
    const slots: Slot[] = ordered().slice(0, dayLimit).map(at => {
      const members = groups.get(at)!
      return { at, triggers: members.length === 1 ? members[0] : members.flat() }
    })
    return {
      at, end, slots, unavailable, limited: until < end - 1 || groups.size > dayLimit,
      starts: slots.reduce((n, slot) => n + slot.triggers.length, 0),
      collisions: slots.filter(slot => slot.triggers.length > 1).length,
    }
  }
  return { after, get until() { return until }, unavailable, add, finish }
}

export function agenda(active: Trigger[], start: number, length: number, after = start - 1) {
  const days = Array.from({ length }, (_, i) => {
    const at = midnight(start, i)
    return dayWindow(at, i === 0 ? after : at - 1)
  })
  // Preview identical rules together, sharing the member list across slots
  // until two different rules actually collide.
  const rules = new Map<string, Trigger[]>()
  for (const t of active) {
    const key = t.every ? `${t.every}:${t.nextAt}` : `${t.timezone || "UTC"} ${t.cron}`
    if (!rules.has(key)) rules.set(key, [])
    rules.get(key)!.push(t)
  }

  for (const members of rules.values()) {
    const trigger = members[0]
    let sample: number[] | undefined
    for (const day of days) {
      if (trigger.nextAt && trigger.nextAt > day.until) continue
      if (trigger.every && !trigger.nextAt) {
        day.unavailable.push(...members)
        continue
      }
      let times: number[]
      try {
        // A single SDK call usually covers an entire week of daily cron.
        // Fall back to independent capped windows for denser calendars.
        if (trigger.cron && length > 1) sample ??= occurrences(trigger, day.after, length + 1)
        times = sample && sample.at(-1)! >= day.until
          ? sample.filter(t => t > day.after && t <= day.until)
          : occurrences(trigger, day.after, dayLimit + 1, day.until)
      } catch {
        // The browser's zone database may not cover every coordinator zone.
        day.unavailable.push(...members)
        continue
      }
      day.add(times, members)
    }
  }
  return days.map(day => day.finish())
}
