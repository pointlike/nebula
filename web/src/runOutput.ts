import { logBuffer } from "./logOutput.ts"
import type { Log, Step, Values } from "./model"

type LogPage = { cursor: number; logs: Log[] }
type Excerpt = { logs: Log[] | null; truncated: boolean }
export type LogResponse = LogPage | Excerpt
export type LogScope = false | "journal" | `invocation=${number}&attempt=${number}`

// A setup snapshot may be the only step with a JSON preview. Keep the
// final handler's logs in view even when its result is null.
export function passedResult(nodes: Step[]) {
  let completed: Step | undefined
  for (let i = nodes.length - 1; i >= 0; i--) {
    const node = nodes[i]
    if (node.status !== "passed") continue
    if (node.kind === "step") return node
    completed ??= node
  }
  return completed
}

export type StepPanel = "Logs" | "Input" | "Output" | "Overview"

// An empty *unfiltered* response is meaningful only after the read finishes.
// Keep a live tail or explicit line link in place even before its first line.
export function defaultPanel(node: Step, values: Values | undefined,
  logs: "hidden" | "loading" | "empty" | "present", linked: boolean): StepPanel {
  if (logs !== "hidden" && (linked || logs !== "empty" || node.status === "running")) return "Logs"
  return node.status === "passed" && values?.output != null ? "Output" : "Overview"
}

// Line numbers and positions are stable, but a later write can finish an
// earlier line. Index only new positions and resolve them in the latest
// snapshot, so stepping through a loaded journal never scans other steps.
export function journalBuffer() {
  const append = logBuffer()
  const positions = new Map<number, number[]>()
  let indexed = 0
  return (writes: Log[]) => {
    const lines = append(writes)
    for (; indexed < lines.length; indexed++) {
      const id = lines[indexed].id
      if (!positions.has(id)) positions.set(id, [])
      positions.get(id)!.push(indexed)
    }
    return {
      lines,
      forStep(id: number) {
        const result = []
        for (const i of positions.get(id) ?? []) {
          if (i >= lines.length) break
          result.push(lines[i])
        }
        return result
      },
    }
  }
}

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
