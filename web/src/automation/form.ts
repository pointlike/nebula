import type { Identity } from "../catalog"
import type { Schedule, Trigger, TriggerConfig } from "../trigger"

export type Choice = "schedule" | "git" | "webhook" | "completion" | "subscription"
export type Editable = Exclude<Choice, "subscription">

export function category(t: Trigger): Choice {
  switch (t.kind) {
    case "cron": case "interval": return "schedule"
    case "github": case "gitlab": return "git"
    default: return t.kind
  }
}

// Only take over expressions the simple controls can represent without loss.
export function simple(cron: string) {
  const match = /^([0-9]|[1-5][0-9]) ([0-9]|1[0-9]|2[0-3]) \* \* (\*|1-5|[0-6])$/.exec(cron)
  if (!match) return
  const [, minute, hour, day] = match
  return {
    time: `${hour.padStart(2, "0")}:${minute.padStart(2, "0")}`,
    frequency: day === "*" ? "daily" : day === "1-5" ? "weekdays" : "weekly",
    weekday: day.length === 1 && day !== "*" ? day : "1",
  }
}

export function draft(target: string, zone: string, t?: Trigger) {
  const cron = t?.cron || "0 9 * * 1-5"
  const preset = simple(cron)
  const git = t?.kind === "github" || t?.kind === "gitlab" ? t : undefined
  return {
    name: t?.name || "", target, revision: t?.revision || "", paused: !!t?.paused,
    ...(preset || { time: "09:00", frequency: "weekdays", weekday: "1" }),
    mode: t?.every ? "interval" : preset ? "simple" : "cron",
    cron, timezone: t?.timezone || (t?.kind === "cron" ? "UTC" : zone), every: t?.every || "1h",
    missed: t?.missed || "latest", limit: String(t?.limit ?? 10),
    provider: git?.kind === "gitlab" ? "gitlab" : "github", event: git?.event || "push",
    repository: git?.repository || "", branches: git?.branches?.join(", ") || "", tags: git?.tags?.join(", ") || "",
    authentication: t?.kind === "webhook" && t.authentication === "hmac" ? "hmac" as const : "bearer" as const,
    secretEnv: t?.secretEnv || "", keepPayload: !!t?.keepPayload, override: t?.kind === "webhook" && t.input !== undefined,
    source: t?.source || "", completion: t?.kind === "completion" ? t.event || "success" : "success",
  }
}
export type Draft = ReturnType<typeof draft>

export function expression(d: Draft) {
  if (!d.time) return ""
  const [hours, minutes] = d.time.split(":")
  const day = d.frequency === "daily" ? "*" : d.frequency === "weekdays" ? "1-5" : d.weekday
  return `${Number(minutes)} ${Number(hours)} * * ${day}`
}

function timing(d: Draft, original?: Trigger): Schedule {
  if (d.mode !== "interval") return { cron: d.mode === "simple" ? expression(d) : d.cron.trim(), timezone: d.timezone.trim() }
  // The interval zone picker is display only. Preserve any stored timezone:
  // a change to it would also restart the interval at the coordinator.
  return { every: d.every.trim(), ...original?.every && original.timezone && { timezone: original.timezone } }
}

export function previewTiming(d: Draft, original?: Trigger) {
  const schedule = timing(d, original)
  const keep = schedule.every && schedule.every === original?.every && !original.paused && !d.paused
  return { ...schedule, nextAt: keep ? original.nextAt : undefined }
}

// Adding source → target must not close a path from target back to source.
// Paused definitions also count; the edge being edited is replaced on save.
export function sources<T extends Identity>(pipelines: T[], triggers: Trigger[], target: Identity, editing?: string) {
  const edges = new Map<string, string[]>()
  for (const t of triggers) {
    if (t.project !== target.project || t.id === editing || t.kind !== "completion" || !t.source) continue
    if (!edges.has(t.source)) edges.set(t.source, [])
    edges.get(t.source)!.push(t.pipeline)
  }
  const blocked = new Set([target.pipeline])
  for (const source of blocked) for (const next of edges.get(source) || []) blocked.add(next)
  return pipelines.filter(p => p.project === target.project && !blocked.has(p.pipeline))
}

export function nameError(name: string, project: string, triggers: Trigger[], editing?: string) {
  if (!/^[a-zA-Z0-9][a-zA-Z0-9._-]{0,99}$/.test(name))
    return "Start with a letter or digit. Use up to 100 letters, digits, dots, underscores or hyphens."
  if (triggers.some(t => t.id !== editing && t.project === project && t.name === name))
    return `A trigger named “${name}” already exists in ${project}.`
}

function patterns(value: string) {
  return value.split(",").map(s => s.trim()).filter(Boolean)
}

// Only send fields for the selected type. Omitting input passes the webhook
// body through; an explicit JSON null is a valid static input.
export function definition(type: Editable, d: Draft, input: unknown, original?: Trigger):
  TriggerConfig & Partial<Pick<Trigger, "id" | "version">> {
  const [project, pipeline] = d.target.split("/")
  const base = {
    project, pipeline, name: d.name, paused: d.paused, revision: d.revision,
    ...original && { id: original.id, version: original.version },
  }
  if (type === "schedule") return {
    ...base, kind: d.mode === "interval" ? "interval" : "cron", ...timing(d, original), input,
    missed: d.missed, ...d.missed === "all" && { limit: Number(d.limit) },
  }
  const event = { ...base, keepPayload: d.keepPayload }
  if (type === "completion") return { ...event, kind: "completion", source: d.source, event: d.completion, input }
  const hook = { ...event, secretEnv: d.secretEnv }
  if (type === "webhook") return {
    ...hook, kind: "webhook", authentication: d.authentication, ...d.override && { input },
  }
  const lab = d.provider === "gitlab"
  return {
    ...hook, kind: lab ? "gitlab" : "github", authentication: lab ? "token" : "hmac",
    event: d.event, repository: d.repository.trim(), input,
    ...d.event === "tag" ? { tags: patterns(d.tags) } : { branches: patterns(d.branches) },
  }
}
