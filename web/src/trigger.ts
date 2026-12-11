import { createSignal, onCleanup, onMount } from "solid-js"
import { createStore, reconcile } from "solid-js/store"
import type { Identity } from "./catalog"
import { request } from "./model"

export const kinds = {
  cron: "Cron", interval: "Interval", webhook: "Webhook",
  github: "GitHub", gitlab: "GitLab", completion: "Pipeline completion",
}
export const events = {
  push: "Push", tag: "Tag", pull_request: "Pull request",
  success: "Successful runs", completed: "All completed runs",
}
export const auth = { bearer: "Bearer token", hmac: "HMAC signature", token: "GitLab token" }
export const missed = { skip: "Skip missed runs", latest: "Run the latest", all: "Catch up to a limit" }
export type Kind = keyof typeof kinds
export type Schedule = { cron?: string; every?: string; timezone?: string }
export type TriggerConfig = Identity & Schedule & {
  name: string; kind: Kind; paused: boolean; revision?: string
  missed?: keyof typeof missed; limit?: number
  authentication?: keyof typeof auth; secretEnv?: string
  event?: keyof typeof events; repository?: string; branches?: string[]; tags?: string[]
  source?: string; input?: unknown; keepPayload?: boolean
}
export type Trigger = TriggerConfig & {
  id: string; version: number; owner: "code" | "dashboard"
  nextAt?: number; dynamic?: boolean; secretReady?: boolean; error?: string
}
export type Delivery = {
  id: string; triggerId: string; version: number; receivedAt: number; scheduledAt?: number
  status: "pending" | "submitted" | "filtered" | "invalid"
  revision: string; run?: string; error?: string; key?: string; duplicates?: number; replayable?: boolean
}
export type TestResult = { status: "matched" | "filtered" | "invalid"; input?: unknown; error?: string }
export const scheduled = (kind: Kind) => kind === "cron" || kind === "interval"
export const hook = (kind: Kind) => kind === "webhook" || kind === "github" || kind === "gitlab"
export const endpoint = (t: Trigger, action: string) => `/api/triggers/${encodeURIComponent(t.id)}/${action}`

// Keep the last good rows on a failed refresh. Reconcile by ID so an unchanged
// response doesn't replace focused controls or reset a delivery's open details.
export function liveList<T extends { id: string }>(url: string) {
  const [items, setItems] = createStore<T[]>([])
  const [loaded, setLoaded] = createSignal(false)
  const [error, fail] = createSignal("")
  let pending: AbortController | undefined
  let disposed = false
  async function refresh() {
    if (disposed) return
    pending?.abort()
    const controller = pending = new AbortController()
    try {
      const rows = await request<T[]>(url, { signal: controller.signal })
      if (controller.signal.aborted) return
      setItems(reconcile(rows || []))
      setLoaded(true)
      fail("")
    } catch (e) {
      if (!controller.signal.aborted) fail((e as Error).message)
    } finally {
      if (pending === controller) pending = undefined
    }
  }
  onMount(() => {
    const update = () => { if (!document.hidden && !pending) void refresh() }
    update()
    const timer = setInterval(update, 15_000)
    document.addEventListener("visibilitychange", update)
    onCleanup(() => {
      disposed = true
      pending?.abort()
      clearInterval(timer)
      document.removeEventListener("visibilitychange", update)
    })
  })
  return { items, loaded, error, refresh }
}

export function createAction() {
  const [busy, setBusy] = createSignal(false)
  const [error, fail] = createSignal("")
  async function run(task: () => Promise<void>) {
    if (busy()) return
    setBusy(true)
    fail("")
    try { await task() }
    catch (e) { fail((e as Error).message) }
    finally { setBusy(false) }
  }
  return { busy, error, run }
}
