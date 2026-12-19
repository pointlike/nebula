import type { Delivery, Source, Trigger } from "../trigger"
import type { EventRecord, Item, Trace } from "./types"

type SourceEvent = Pick<EventRecord, "receiptId" | "id" | "receivedAt"> & {
  status: "pending" | "processed" | "ignored"; deliveries: Delivery[]
}
export type History = Delivery[] | SourceEvent[]

const retained = (d: Delivery) => d.replayable && !d.scheduledAt && d.status !== "pending"

// History carries only metadata. A shared receipt is available if a subscription
// kept the event, but that does not make its sibling deliveries replayable.
export function choices(history: History) {
  const options: { id: string; label: string; at: number }[] = []
  for (const row of history) {
    if ("receiptId" in row) {
      if (row.status === "processed" && row.deliveries.some(retained)) {
        options.push({ id: row.receiptId, label: row.id, at: row.receivedAt })
      }
    } else if (retained(row)) {
      options.push({ id: row.id, label: row.key || row.id, at: row.receivedAt })
    }
  }
  return options
}

// A direct link can be older than the history window. Verify the selected
// route on the trace itself; never borrow the payload of another delivery.
export function fixture(item: Item, id: string, trace: Trace) {
  if ("pipeline" in item) {
    const d = trace.deliveries[0]
    if (!d || d.id !== id || d.triggerId !== item.id || !retained(d) || d.payload === undefined) return
    let payload: unknown = d.payload
    if (d.kind === "webhook") {
      if (!payload || typeof payload !== "object" || !("body" in payload)) return
      payload = payload.body
    }
    return { label: d.key || id, payload }
  }
  const e = trace.event
  if (e?.receiptId !== id || e.sourceId !== item.id || !e.retained || e.payload === undefined ||
      trace.deliveries.some(d => d.status === "pending")) return
  return { label: e.id, payload: e.payload }
}

export function example(item: Item, triggers: Trigger[]): unknown {
  switch (item.kind) {
    case "external": {
      const type = item.events?.[0] || Object.keys(item.signals || {})[0] ||
        triggers.find(t => t.id === item.subscriptions?.[0])?.event || "example"
      const signal = item.signals && Object.hasOwn(item.signals, type)
      return { type, data: signal ? { runId: "example-run", key: "example", data: {} } : {} }
    }
    case "subscription":
      return { type: item.event, data: {} }
    case "completion":
      return { run: { id: "example", project: item.project, pipeline: item.source, revision: "a".repeat(64), status: "passed" } }
    case "github":
    case "gitlab": {
      const sha = "a".repeat(40)
      const request = item.event === "pull_request"
      return {
        event: item.event, repository: item.repository || "org/repository",
        branch: item.event === "tag" ? "" : (item.branches?.[0] || "main").replaceAll("*", "main"),
        tag: item.event === "tag" ? (item.tags?.[0] || "v1.0").replaceAll("*", "1.0") : "",
        commit: { sha: request ? "" : sha }, head: { sha: request ? sha : "" }, action: request ? "opened" : "", body: {},
      }
    }
    default: return {}
  }
}

export function headerNames(source: Source) {
  return (source.headers || []).map(h => h.toLowerCase())
    .filter(h => h !== "authorization" && h !== source.header?.toLowerCase())
}

export function testBody(item: Item, payload: unknown, fromHistory: boolean, fields: FormData) {
  if ("pipeline" in item) return { payload }
  if (fromHistory) return { payload, normalized: true }
  if (item.kind === "external") return { payload }
  const headers = Object.fromEntries(headerNames(item).map(h => [h, fields.get(`header:${h}`)]).filter(([, v]) => v))
  return { payload: { body: payload, event: item.eventHeader ? fields.get("event") : "", headers } }
}
