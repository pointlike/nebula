import type { Grant } from "../session"
import type { SettingsView } from "./routes"
import { settings as retention, type Settings as Retention } from "./storage.ts"

type Defaults = { defaultQueue?: string; defaultPriority?: string }
type Limits = { maxParallelism?: number; maxTimeout?: string }
type Project = Defaults & { allowedQueues?: string[]; allowedPools?: string[]; limits?: Limits }
export type Settings = Defaults & Limits & {
  maxRuns?: number; maxReady?: number; preemptForCritical?: boolean; defaultTimeout?: string
  auditRetentionDays?: number; deliveryRetentionDays?: number; maxPendingEvents?: number; maxPendingBytes?: number
}
export type ResourcePolicy = {
  description?: string; archived?: boolean
  weight?: number; maxConcurrentRuns?: number; maxAgents?: number
}
type Inventory = Record<string, ResourcePolicy>
type Config = {
  settings?: Settings; projects?: Record<string, Project>; retention?: Retention
  queues?: Inventory; pools?: Inventory; grants?: Grant[]
}
export type AdminState = { version: number; config: Config; owners?: Record<string, string> }
type Update = { version: number; config: Config }

export function grantOwner(state: AdminState, g: Grant) {
  return state.owners?.[`grants/${g.subject} ${g.role} ${g.scope}`]
}

export function projectPolicy(config: Config, name: string) {
  return config.projects && Object.hasOwn(config.projects, name) ? config.projects[name] : undefined
}

export function activeNames(inventory?: Inventory) {
  return Object.entries(inventory || {}).filter(([, item]) => !item.archived).map(([name]) => name).sort()
}

export const projectID = /^[a-zA-Z0-9][a-zA-Z0-9._\-]{0,99}$/

export function resourceKey(view: SettingsView, project: string) {
  if (view === "projects") return `projects/${project}`
  return view === "retention" ? "retention" : "settings"
}

function count(raw: string, label: string) {
  const value = raw?.trim()
  if (!value) return undefined
  if (!/^\d+$/.test(value) || !Number.isSafeInteger(Number(value))) {
    throw new Error(`${label} must be a nonnegative whole number.`)
  }
  return Number(value) || undefined
}

function names(list: string) {
  const values = new Set(list?.split(",").map(s => s.trim()).filter(Boolean))
  return values.size ? [...values] : undefined
}

// Settings is one replaceable resource even though its fields live on two
// tabs. Never post the rest of the snapshot or drop the other tab's values.
export function update(state: AdminState, view: SettingsView, data: Record<string, string>, project = ""): Update {
  const { config, version } = state
  const owner = state.owners?.[resourceKey(view, project)]
  if (owner) throw new Error(`Managed by ${owner}. Edit the manifest to change this policy.`)
  const settings = { ...config.settings }
  if (view === "retention") return { version, config: { retention: retention(data, true) } }
  if (view === "automation") {
    settings.auditRetentionDays = count(data.auditRetentionDays, "Audit retention")
    settings.deliveryRetentionDays = count(data.deliveryRetentionDays, "Delivery retention")
    settings.maxPendingEvents = count(data.maxPendingEvents, "Pending events")
    settings.maxPendingBytes = count(data.maxPendingBytes, "Pending bytes")
    return { version, config: { settings } }
  }

  const defaults = {
    defaultQueue: data.defaultQueue?.trim() || undefined,
    defaultPriority: data.defaultPriority || undefined,
  }
  const limits = {
    maxParallelism: count(data.maxParallelism, "Parallel steps"),
    maxTimeout: data.maxTimeout?.trim() || undefined,
  }
  if (view === "projects") {
    if (!projectID.test(project)) throw new Error("Enter a valid project name.")
    const allowedQueues = names(data.allowedQueues)
    if (allowedQueues && defaults.defaultQueue && !allowedQueues.includes(defaults.defaultQueue)) {
      throw new Error("Include the default queue in allowed queues or choose another default.")
    }
    const policy = { ...defaults, limits, allowedQueues, allowedPools: names(data.allowedPools) }
    return { version, config: { projects: { [project]: policy } } }
  }
  return { version, config: { settings: {
    ...settings, ...defaults, ...limits,
    defaultTimeout: data.defaultTimeout?.trim() || undefined,
    maxRuns: count(data.maxRuns, "Concurrent runs"),
    maxReady: count(data.maxReady, "Ready attempts"),
    preemptForCritical: data.preemptForCritical ? data.preemptForCritical === "true" : undefined,
  } } }
}
