import { createSignal, onCleanup, onMount } from "solid-js"
import { post } from "./catalog"
import { createAction, request, type Resources } from "./model"
import type { Metrics } from "./simulation"

type Descriptor = { name: string; version: string; protocol: number; digest: string; handlers: string[] | null }
type Provider = { agent: string; name: string; version: string; digest: string; state: string }
export type ExtensionInfo = { handler: string; expected?: Descriptor | null; providers: Provider[] | null }
export type ExtensionRequest = { handler: string; agents?: string[]; since?: string }
export type ExtensionImpact = ExtensionInfo & RemovalImpact
export type RemovalImpact = {
  since: string; removed: string[] | null; pipelines: string[] | null; stalled: string[] | null
  baseline?: Metrics | null; projected?: Metrics | null; warnings?: string[] | null
}

export type AgentState = {
  id: string; pool: string; os: string; arch: string; labels?: string[]; handlers?: string[]
  container?: boolean; network?: boolean; containerOnly?: boolean; maxConcurrent: number
  capacity: Resources; used: Resources; reserved: Resources; running: number
  draining: boolean; maintenance?: boolean; pins?: number
}
// The scheduler snapshot is the read-only fallback when fleet data is unavailable.
export type Agent = AgentState & {
  version?: string; protocol?: number; fingerprint?: string; connected?: boolean; healthy?: boolean
  lastSeen?: number; since?: number; certExpires?: number; problem?: string; state?: string
  quarantined?: boolean; manualDrain?: boolean; pending?: number; receipts?: number
  blockers?: string[]; events?: { at: number; kind: string; reason?: string }[]; extensions?: Descriptor[] | null
}
type Manifest = { version: string; minProtocol: number; maxProtocol: number; storage: number; history: number }
export type PlanRequest = {
  kind: "maintenance" | "upgrade"; ids?: string[]; pool?: string; labels?: string[]
  batchSize: number; canary: number; minAvailable: number; since?: string; version?: string; target?: Manifest
}
export type Plan = {
  kind: PlanRequest["kind"]; current: Manifest; target?: Manifest; compatible: boolean; rollback: boolean
  minAvailable: number; blockers?: string[]; warnings?: string[]; baseline?: Metrics
  batches: { ids: string[]; available: number; projected?: Metrics; stalled?: string[] }[]
}
type Rollout = {
  plan: Plan; index: number; phase: "ready" | "entering" | "maintenance" | "complete" | "aborted"
  revision: number; started: number; blockers?: string[]
}
type Command = ({ action: "start" } & PlanRequest) | { action: "advance" | "abort"; revision: number }
type View = { current: Manifest; agents: Agent[]; rollout?: Rollout }
export type Diagnostics = { findings: { check: string; level: "ok" | "warning" | "error"; detail: string; remedy?: string }[] }

export const actions = {
  drain: "Drain", undrain: "Remove drain", quarantine: "Quarantine", release: "Release quarantine",
  enter: "Enter maintenance", exit: "Exit maintenance",
}
export type Action = keyof typeof actions
export const labels = (value: string) => value.split(",").map(s => s.trim()).filter(Boolean)
export const active = (r?: Rollout) => r?.phase === "ready" || r?.phase === "entering" || r?.phase === "maintenance"

export function createFleet(inventoryOpen: () => boolean) {
  const [view, setView] = createSignal<View>()
  const [error, fail] = createSignal("")
  const change = createAction()
  const controller = new AbortController()
  let pending: AbortController | undefined

  async function refresh() {
    if (pending || controller.signal.aborted) return
    const c = pending = new AbortController()
    try {
      const current = await request<View>("/api/fleet", { signal: c.signal })
      if (!c.signal.aborted) {
        setView(current)
        fail("")
      }
    } catch (e) { if (!c.signal.aborted) fail((e as Error).message) }
    finally { if (pending === c) pending = undefined }
  }
  function poll() {
    if (!document.hidden && !change.busy() && (inventoryOpen() || active(view()?.rollout))) void refresh()
  }
  onMount(() => {
    poll()
    const timer = setInterval(poll, 4000)
    document.addEventListener("visibilitychange", poll)
    onCleanup(() => {
      clearInterval(timer)
      document.removeEventListener("visibilitychange", poll)
      controller.abort()
      pending?.abort()
    })
  })

  const disabled = () => !view() || !!error() || change.busy()
  function apply(operation: () => Promise<void>) {
    if (disabled()) return
    return change.run(async () => {
      // A late poll must not overwrite an action result or a new rollout revision.
      pending?.abort()
      pending = undefined
      try { await operation() }
      catch (e) { await refresh(); throw e }
    })
  }
  function update(action: Action, ids: string[]) {
    if (!ids.length || (ids.length > 1 && !confirm(`${actions[action]} for ${ids.length} selected agents?`))) return
    return apply(async () => {
      setView(await post<View>("/api/fleet", { action, ids }, controller.signal))
    })
  }
  function rollout(command: Command) {
    return apply(async () => {
      const result = await post<Rollout>("/api/fleet/rollout", command, controller.signal)
      setView(current => current && { ...current, rollout: result })
      await refresh()
    })
  }
  return { view, error, disabled, change, poll, refresh, update, rollout }
}
export type FleetAPI = ReturnType<typeof createFleet>
