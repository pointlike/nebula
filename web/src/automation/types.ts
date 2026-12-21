import type { Catalog, Pipeline } from "../catalog"
import type { Delivery, Kind, SignalRoute, Source, Trigger } from "../trigger"
import type { Run } from "../model"

export type Page = "triggers" | "sources" | "activity" | "upcoming" | "edit" | "test"
export type Item = Trigger | Source
// Coordinator timestamps throughout Automation are Unix microseconds.
export type Entry = Delivery & {
  project: string; pipeline: string; name: string; kind: Kind
  original?: string; runStatus?: string; input?: unknown; payload?: unknown
}
export type EventRecord = {
  receiptId: string; id: string; type: string; version: number; receivedAt: number
  sourceId: string; name: string; project: string; duplicates: number; bytes: number
  signal?: SignalRoute; signalRun?: string; retained?: boolean; payload?: unknown
}
export type Trace = { event?: EventRecord; deliveries: Entry[] }
export type ActivityStatus = Delivery["status"] | "signal" | "ignored"
export type ActivityRow = { event?: EventRecord; delivery?: Entry; status: ActivityStatus }
export type HistoryPage = { rows: ActivityRow[]; counts: Record<ActivityStatus, number>; total: number }
export type Summary = {
  triggers: Record<string, { count: number; latest?: Entry }>
  sources: Record<string, { count: number; latest?: EventRecord }>
}

export type View = {
  catalog: Catalog; pipe?: Pipeline; triggers: Trigger[]; sources: Source[]; runs: Run[]
  page: Page; query: URLSearchParams; now: number; revision: number
  href: (change: Record<string, string>, page?: Page) => string
  inspect: (kind: "trigger" | "source" | "event" | "delivery" | "run" | "pipeline", id: string) => string
  test: (item: Item, load?: string) => string
  issue: (item: Item) => string
  change: (item: Item, operation: "pause" | "resume" | "delete") => Promise<void>
  changing: () => boolean
  changeError: (item: Item) => string
  refresh: () => Promise<void>
  saved: (trigger: Trigger) => Promise<void>
}
