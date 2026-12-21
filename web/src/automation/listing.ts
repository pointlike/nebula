import { auth, kinds, scheduled, type Source, type Trigger } from "../trigger.ts"
import type { Item } from "./types"

export const triggerTypes = { schedule: "Schedule", ...kinds }
export const sourceTypes = { external: "External", webhook: "Webhook" }
export const state = (item: Item, issue: string) => item.paused ? "Paused" : issue ? "Issue" : "Active"

export function condition(t: Trigger) {
  switch (t.kind) {
    case "interval": return `Every ${t.every}`
    case "cron": {
      const [m, h, date, month, day] = t.cron!.trim().split(/\s+/)
      const days = ["Sunday", "Monday", "Tuesday", "Wednesday", "Thursday", "Friday", "Saturday", "Sunday"]
      const when = day === "*" ? "Daily" : day === "1-5" ? "Weekdays" : days[+day]
      const simple = date === "*" && month === "*" && when && /^\d+$/.test(m) && /^\d+$/.test(h)
      const at = simple ? `${when} at ${h.padStart(2, "0")}:${m.padStart(2, "0")}` : t.cron
      return `${at} · ${t.timezone || "UTC"}`
    }
    case "completion": return `${t.source} · ${t.event === "success" ? "On success" : "On completion"}`
    case "subscription": return `${t.stream} · ${t.event}`
    case "webhook": return `Webhook · ${auth[t.authentication || "bearer"]}`
    default: {
      const event = t.event === "pull_request" ? t.kind === "gitlab" ? "Merge request" : "Pull request" : t.event === "tag" ? "Tag" : "Push"
      const patterns = t.event === "tag" ? t.tags : t.branches
      return `${t.kind === "github" ? "GitHub" : "GitLab"} · ${event}${patterns?.length ? " → " + patterns.join(", ") : ""}`
    }
  }
}

// A source can deliver to several subscriptions and signal existing runs.
// Resolve only its published subscription IDs, never infer routes from names.
export function sourceRoutes(source: Source, triggers: Map<string, Trigger>) {
  const subscriptions = source.subscriptions || []
  const signals = Object.values(source.signals || {})
  const pipelines = new Set<string>()
  for (const id of subscriptions) {
    const trigger = triggers.get(id)
    if (trigger?.project === source.project) pipelines.add(trigger.pipeline)
  }
  for (const signal of signals) pipelines.add(signal.pipeline)
  const n = subscriptions.length, m = signals.length
  return {
    label: [n && `${n} subscription${n === 1 ? "" : "s"}`, m && `${m} signal${m === 1 ? "" : "s"}`].filter(Boolean).join(" · ") || "No routes",
    targets: [...pipelines],
  }
}

type Filters = { kind: string; owner: string; status: string; search: string }

// Counts share all criteria except the selected tab. Pending counts sources
// with backlog; it overlaps active, paused and unhealthy definitions.
export function filterItems(items: Item[], filters: Filters, issue: (item: Item) => string, extra: (item: Item) => string) {
  const term = filters.search.trim().toLowerCase().replace(/\s*\/\s*/g, "/")
  const counts = { All: 0, Active: 0, Paused: 0, Issue: 0, Pending: 0 }
  const rows = items.filter(item => {
    const trigger = "pipeline" in item
    if (filters.kind === "schedule" ? !trigger || !scheduled(item.kind) : filters.kind && item.kind !== filters.kind) return false
    if (trigger && filters.owner && item.owner !== filters.owner) return false
    if (term) {
      const fields = trigger
        ? [`${item.project}/${item.pipeline}`, item.repository, condition(item), kinds[item.kind], item.event, scheduled(item.kind) ? "schedule" : ""]
        : [item.provider, item.events, Object.keys(item.signals || {})]
      if (![item.name, item.project, item.id, item.kind, ...fields, extra(item)].join(" ").toLowerCase().includes(term)) return false
    }
    const status = state(item, issue(item))
    const pending = !trigger && item.pending > 0
    counts.All++
    counts[status]++
    if (pending) counts.Pending++
    return !filters.status || filters.status === status || filters.status === "Pending" && pending
  })
  return { rows, counts }
}

export function inventoryPage(items: Item[], requested: number) {
  const size = 25
  const pages = Math.max(1, Math.ceil(items.length / size))
  const page = Number.isSafeInteger(requested) && requested > 0 ? Math.min(requested, pages) : 1
  const start = (page - 1) * size
  return { page, pages, start, rows: items.slice(start, start + size) }
}
