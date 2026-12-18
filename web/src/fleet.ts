import { createSignal, onSettled } from "solid-js"
import { post } from "./catalog"
import { blocker, canApply, upgradeBatch } from "./cluster/agentState"
import { createPoll } from "./cluster/poll"
import { createAction, type Resources } from "./model"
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
  id: string; pool: string; os: string; arch: string; labels?: string[] | null; handlers?: string[] | null
  bindings?: { name: string; type?: string }[]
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
export type Rollout = {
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

export function createFleet(unavailable: () => boolean) {
  const [view, setView] = createSignal<View>()
  const change = createAction()
  const controller = new AbortController()
  const { watch, refresh, cancel, error, stale } = createPoll<View>(() => "/api/fleet", change.busy, setView)
  onSettled(() => {
    const stop = watch(4000)
    return () => {
      stop()
      controller.abort()
    }
  })

  const disabled = () => controller.signal.aborted || !view() || stale() || change.busy() || unavailable()
  function apply(operation: () => Promise<void>) {
    if (disabled()) return
    return change.run(async () => {
      // A late poll must not overwrite an action result or a new rollout revision.
      cancel()
      try { await operation() }
      catch (e) { await refresh(); throw e }
    })
  }
  function update(action: Action, ids: string[], applied: () => void) {
    if (!ids.length) return
    return apply(async () => {
      // Polling continues during confirmation. Recheck the exact set shown
      // in the dialog, even if a target has since disappeared from the UI.
      const current = view()!
      const targets = new Set(ids), upgrading = upgradeBatch(current.rollout)
      for (const a of current.agents || []) {
        if (targets.has(a.id) && canApply(a, action) && !blocker(a, action, upgrading)) targets.delete(a.id)
      }
      if (targets.size) throw new Error(`Fleet changed. Check the selection and blockers before retrying: ${[...targets].join(", ")}.`)
      setView(await post<View>("/api/fleet", { action, ids }, controller.signal))
      applied()
    })
  }
  function rollout(command: Command) {
    return apply(async () => {
      const result = await post<Rollout>("/api/fleet/rollout", command, controller.signal)
      setView(current => current && { ...current, rollout: result })
      await refresh()
    })
  }
  return { view, error, disabled, change, refresh, update, rollout }
}
export type FleetAPI = ReturnType<typeof createFleet>
