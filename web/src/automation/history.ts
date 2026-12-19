import type { Delivery, Trigger } from "../trigger"
import type { ActivityRow, ActivityStatus, Entry, EventRecord, HistoryPage } from "./types"

export const statuses: ActivityStatus[] = ["invalid", "pending", "filtered", "submitted", "signal", "ignored"]
export const pageSize = 20

// Only history fields enter the request. Opening an inspector or changing
// another tab's saved filters must not restart this page's live query.
export function historyFilters(query: URLSearchParams) {
  const field = (name: string) => query.get(name) || ""
  const range = field("activityRange")
  const page = Number(field("activityPage"))
  const status = statuses.find(s => s === field("activityStatus")) || ""
  const filters = {
    project: field("project"), pipeline: field("activityPipeline"),
    source: field("activitySource"), trigger: field("activityTrigger"),
    range: range === "7d" || range === "all" ? range : "24h",
    scope: field("activityScope") === "deliveries" && status !== "signal" && status !== "ignored" ? "deliveries" : "",
    status, search: field("activitySearch"),
    page: Number.isSafeInteger(page) && page > 0 ? page : 1,
  }
  const params = new URLSearchParams()
  for (const [name, value] of Object.entries(filters)) if (value) params.set(name, String(value))
  return { ...filters, url: `/api/automation/activity?${params}` }
}

export function pagination(result: HistoryPage, requested: number) {
  const pages = Math.max(1, Math.ceil(result.total / pageSize))
  const page = Math.min(requested, pages)
  const start = (page - 1) * pageSize
  return { page, pages, start, end: start + result.rows.length }
}

export function outcomeCount(result: HistoryPage | undefined, status: ActivityStatus | "") {
  if (!result) return "—"
  const count = (id: ActivityStatus) => result.counts[id] || 0
  return status ? count(status) : statuses.reduce((n, id) => n + count(id), 0)
}

// A signal and multiple subscriptions may share a receipt. A pending or
// filtered subscription must never inherit the signal's existing run.
export function rowRun(row: ActivityRow) {
  return row.status === "signal" ? row.event?.signalRun : row.delivery?.run
}

// Source event IDs are supplied by senders and aren't unique across sources.
// Direct hooks, schedules, completions and replays have no receipt to open.
export function origin(event?: EventRecord, delivery?: Entry) {
  if (event) return { kind: "event" as const, id: event.receiptId, text: event.id || event.receiptId }
  if (delivery?.original) return { kind: "delivery" as const, id: delivery.original, text: `Replay of ${delivery.original}` }
  const key = delivery?.key || ""
  if (key.startsWith("run:")) return { kind: "run" as const, id: key.slice(4), text: key.slice(4) }
  const text = delivery?.scheduledAt ? "Scheduled" : key.startsWith("replay:") ? "Replay" : key.replace(/^hook:/, "")
  return { kind: "delivery" as const, id: delivery?.id || "", text: text || delivery?.id || "—" }
}

export function replayBlock(delivery: Entry, trigger?: Trigger, issue?: string) {
  if (!trigger || trigger.id !== delivery.triggerId || trigger.project !== delivery.project) return "The original trigger is unavailable."
  if (delivery.status === "pending") return "This delivery is still pending. Wait for it to finish before replaying."
  if (!delivery.replayable) return "Replay unavailable. Only schedules and deliveries with retained payloads support replay."
  if (trigger.paused) return "Resume the trigger to replay this delivery."
  if (issue || trigger.error) return `Resolve the trigger issue before replaying: ${issue || trigger.error}`
}

// History is newest first, with a stable server-side tie-break for deliveries
// in the same microsecond. The inspected delivery can predate this limited list.
export function comparison(history: Delivery[], current: Entry, picked: string) {
  const own = history.filter(d => d.triggerId === current.triggerId)
  const options = own.filter(d => d.id !== current.id)
  const index = own.findIndex(d => d.id === current.id)
  const previous = index < 0 ? options.find(d => d.receivedAt < current.receivedAt) : own[index + 1]
  const selected = options.find(d => d.id === picked) || options.find(d => d.id === current.original)
    || previous || options.at(-1)
  return { options, selected }
}
