export type AuditEvent = { id: number; at: number; actor: string; action: string; target: string; result: string }
export const pageSize = 100
export const auditFields = ["actor", "action", "target", "result"] as const
const filters = ["q", ...auditFields, "from", "to"]
const root = "#@access/audit"

export function auditHref(params: URLSearchParams, change: Record<string, string> = {}) {
  const next = new URLSearchParams(params)
  for (const [field, value] of Object.entries(change)) {
    if (value) next.set(field, value)
    else next.delete(field)
  }
  return root + (next.size ? `?${next}` : "")
}

function validNumber(value: string) {
  return /^\d+$/.test(value) && Number.isSafeInteger(Number(value))
}

// Inspector navigation is local to a page. Only the server's query parameters
// participate in the request key, so opening a row doesn't reload the list.
export function auditRoute(hash: string) {
  const query = new URLSearchParams(hash.split("?")[1])
  const params = new URLSearchParams()
  for (const field of filters) {
    const value = query.get(field)
    if (value) params.set(field, value)
  }
  const base = auditHref(params)
  const before = query.get("before") || ""
  const event = query.get("event") || query.get("id") || ""
  const from = params.get("from"), to = params.get("to")
  let error = ""
  if (from && !validNumber(from) || to && !validNumber(to)) error = "Use Unix microseconds for audit time limits."
  else if (to && Number(from) >= Number(to)) error = "The end time must be later than the start time."
  else if (before && (!validNumber(before) || !Number(before))) error = "Invalid audit page cursor."
  if (before) params.set("before", before)
  return { params, base, before, event: validNumber(event) ? Number(event) : 0, error }
}

// datetime-local uses wall time. Preserve subsecond precision (and the
// original UTC offset during a DST fold) when editing an unrelated filter.
export function localTime(us: string | null) {
  if (!us || !validNumber(us)) return ""
  const date = new Date(Number(us) / 1000)
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 19).replace(/:00$/, "")
}

export function searchParams(fields: Record<string, string>, previous: URLSearchParams, now = Date.now()) {
  const params = new URLSearchParams()
  for (const field of filters) {
    let value = fields[field]?.trim()
    if (!value) continue
    if (field === "from" || field === "to") {
      const original = previous.get(field)
      value = original && value === localTime(original) ? original : String(new Date(value).getTime() * 1000)
    }
    params.set(field, value)
  }
  // Resolve presets once so paging and shared links refer to the same window.
  if (fields.range === "1" || fields.range === "24") {
    params.set("from", String((now - Number(fields.range) * 3_600_000) * 1000))
    params.set("to", String(now * 1000))
  }
  return params
}

export function resultTone(result: string) {
  if (/^(ok|accepted|success|allowed|2\d\d)$/i.test(result)) return "green"
  if (/^(denied|forbidden|failed|failure|error|[45]\d\d)$/i.test(result)) return "red"
  return "neutral"
}

export const isSubject = (text: string) => /^(user|team|service):[a-zA-Z0-9][\w.-]*$/.test(text)
const isPipeline = (text: string) => /^[a-zA-Z0-9][\w.-]*\/[a-zA-Z0-9][\w.-]*$/.test(text)
type Entity = { kind: "Identity" | "Binding" | "Pipeline" | "Run" | "Agent" | "Queue" | "Boundary"; name: string }

// Targets are audit text, not URLs. Recognize the coordinator's recorded
// formats and leave unrecognized fields as plain text in the event details.
export function auditEntities({ action, target }: Pick<AuditEvent, "action" | "target">) {
  const entities: Entity[] = []
  function add(kind: Entity["kind"], name?: string) {
    if (name) entities.push({ kind, name })
  }
  function scope(value = "") {
    if (isPipeline(value)) add("Pipeline", value)
    if (/^(secret|resource):[\w.-]+$/.test(value)) add("Binding", value)
    if (/^agent:[\w.-]+$/.test(value)) add("Agent", value.slice(6))
  }
  const parts = target.split(/\s+/)
  if (action === "launch") {
    // Standalone launches have no pipeline prefix.
    const [run, as] = target.split(" as ")
    const names = run.split(" ")
    if (isPipeline(names[0])) scope(names.shift())
    add("Run", names.join(" "))
    if (as && isSubject(as)) add("Identity", as)
  } else if (["cancel", "priority", "signal", "preempt", "download"].includes(action)) {
    add("Run", parts[0])
  } else if (["drain", "undrain", "enter", "exit", "quarantine", "release"].includes(action)) {
    for (const agent of target.split(",")) add("Agent", agent.trim())
  } else if (action === "pause" || action === "unpause") {
    add("Queue", target)
  } else if (action === "publish") {
    for (const item of target.split(",")) scope(item.trim().split(" ")[0])
  } else if (target.startsWith("/api/pipelines/")) {
    scope(target.split("/").slice(3, 5).join("/"))
  } else {
    for (const name of parts) if (isSubject(name)) add("Identity", name)
    if (action === "boundary" || action === "clear-boundary") add("Boundary", parts[0])
    scope(parts.at(-1))
    if (parts.length > 1 && isPipeline(parts[0])) add("Pipeline", parts[0])
  }
  return entities
}
