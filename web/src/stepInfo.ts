import type { Step } from "./model"

// Invocation windows are contiguous. Never borrow a name or status from a
// different window when following an edge to a step outside the page.
export function stepAt(nodes: Step[], id: number) {
  const node = nodes[id - (nodes[0]?.id ?? 1)]
  return node?.id === id ? node : undefined
}

export function dependencies(node: Step) {
  return [...new Set([...(node.data ?? []), ...(node.control ?? [])])]
}

// Index only the loaded window. The same edge may carry both data and control.
export function dependentsByStep(nodes: Step[]) {
  const index = new Map<number, number[]>()
  for (const node of nodes) {
    for (const id of dependencies(node)) {
      if (!stepAt(nodes, id)) continue
      const list = index.get(id)
      if (list) list.push(node.id)
      else index.set(id, [node.id])
    }
  }
  return index
}

// Options arrive with the first attempt and can be redacted by the
// coordinator. In either case their absence alone doesn't imply a host.
export function implicitHost(node: Step, unrestricted: boolean) {
  const handler = node.handler || node.name
  return node.kind === "step" && !node.reusedFrom && !!node.attempts && !node.options?.environment &&
    (!!node.options || unrestricted) && (handler === "exec" || handler.startsWith("workspace."))
}

// A run-wide issue is useful for navigation, but isn't necessarily the
// prerequisite that blocked this step.
export function relatedStep(node: Step, nodes: Step[], issue?: number) {
  const blocked = node.status === "blocked"
  if (!blocked && node.status !== "pending") return
  for (const edges of [node.data, node.control]) {
    for (const id of edges ?? []) {
      const target = stepAt(nodes, id)
      if (!target) continue
      if (blocked && target.status === "failed") return { id, title: "Blocked by" }
      if (!blocked && (target.status === "running" || target.status === "waiting")) return { id, title: "Waiting for" }
    }
  }
  if (blocked) {
    const id = issue ?? nodes.find(n => n.status === "failed")?.id
    if (id && id !== node.id) return { id, title: "Inspect run issue" }
  }
}

export function commandText(input: unknown) {
  const argv = (input as { argv?: unknown } | undefined)?.argv
  if (!Array.isArray(argv) || !argv.length || !argv.every(arg => typeof arg === "string")) return
  return argv.map(arg => /^[\w./:=+-]+$/.test(arg) ? arg : JSON.stringify(arg)).join(" ")
}

// Keep structured previews in the output viewer. Only summarize small flat
// records inline, without interpreting field names or flattening nested data.
export function outputSummary(value: unknown) {
  if (value == null) return
  if (Array.isArray(value)) return `${value.length} ${value.length === 1 ? "item" : "items"}`
  if (typeof value !== "object") {
    const text = value === "" ? '""' : String(value)
    return text.length > 120 ? text.slice(0, 120) + "…" : text
  }
  const keys = Object.keys(value)
  if (keys.length && keys.length <= 4) {
    const fields = Object.entries(value)
    if (fields.every(([, v]) => v === null || typeof v !== "object")) {
      const text = fields.map(([k, v]) => `${k}: ${v === "" ? '""' : v}`).join(" · ")
      if (text.length <= 120) return text
    }
  }
  return `${keys.length} ${keys.length === 1 ? "field" : "fields"}`
}
