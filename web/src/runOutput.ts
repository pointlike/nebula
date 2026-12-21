import { logBuffer } from "./logOutput.ts"
import type { Log, Step } from "./model"

type LogPage = { cursor: number; logs: Log[] }
type Excerpt = { logs: Log[] | null; truncated: boolean }
export type LogResponse = LogPage | Excerpt
export type LogScope = false | "journal" | `invocation=${number}&attempt=${number}`

// Line links require absolute numbers from the journal. Otherwise, request
// only a physical handler's latest attempt. Waits, reused results and steps
// that never ran open directly on their details.
export function developerLogs(node: Step | undefined, options: { allowed: boolean; linked: boolean; loaded: boolean }): LogScope {
  if (!node || !options.allowed) return false
  if (options.linked) return "journal"
  if (node.kind !== "step" || node.reusedFrom) return false
  if (!node.attempts && !node.startedAt && ["blocked", "canceled", "pending", "ready"].includes(node.status)) return false
  return options.loaded ? "journal" : `invocation=${node.id}&attempt=${node.attempts || 1}`
}

export function excerpt(data: Excerpt, cursor: number) {
  return { cursor, lines: logBuffer()(data.logs ?? []), truncated: data.truncated }
}

export type Excerpts = Map<string, ReturnType<typeof excerpt>>

// Keep a small window for back/forward navigation. The journal cursor
// invalidates individual snapshots without fetching any unselected steps.
export function rememberExcerpt(previous: Excerpts, scope: string, value: ReturnType<typeof excerpt>) {
  const recent = new Map(previous)
  recent.delete(scope)
  if (recent.size >= 6) recent.delete(recent.keys().next().value!)
  recent.set(scope, value)
  return recent
}
