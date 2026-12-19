import { request, runHref, type Run } from "./model"
import type { RerunRequest } from "./rerun"
import type { Schema } from "../../internal/orchestration/inputs"

export type Field = Schema[string]
export type Revision = {
  digest: string; created: number; source: string; entry: string
  metadata: {
    name: string; title?: string; description?: string; priority?: string; queue?: string
    jobs?: number; timeoutMs?: number; queueTimeoutMs?: number
    inputs?: Schema
  }
}
export type Identity = { project: string; pipeline: string }
export type Pipeline = Identity & Revision & {
  current: string; state: "active" | "disabled" | "archived"; version: number
  queue: string; priority: string; allowRun: boolean
}
export type Catalog = {
  pipelines: Pipeline[]
  permissions?: Record<string, string[]>
  queues: string[]
  timeoutMs: number
  diagnostics: string[] | null
}
export type Launch = {
  revision: string; input: unknown; queue?: string; priority?: string
  jobs?: number; timeoutMs?: number; previews?: boolean
}
export const priorities = ["critical", "high", "normal", "low", "idle"]
export const key = (p: Identity | Run) => `${p.project}/${p.pipeline}`
export const canRun = (p: Pipeline, admin: boolean) => p.state === "active" && (admin || p.allowRun)
export const href = (p: Identity | Run) => `#@pipelines/${key(p)}`
export const api = (p: Identity | Run) => `/api/pipelines/${key(p)}`
export const title = (p: Pipeline) => p.metadata.title || p.metadata.name || p.pipeline
export const description = (p: Pipeline) => p.metadata.description || (title(p) !== p.pipeline ? title(p) : p.entry)
export const short = (digest: string) => digest.slice(0, 10)
export const post = <T>(url: string, value: unknown, signal?: AbortSignal) => request<T>(url, {
  method: "POST", headers: { "Content-Type": "application/json", "X-Nebula-Action": "schedule" },
  body: JSON.stringify(value), signal,
})
export async function launch(p: Identity | Run, value: unknown) {
  const { id } = await post<{ id: string }>(api(p) + "/run", value)
  location.hash = encodeURIComponent(id)
}

export async function launchRerun(value: RerunRequest, signal: AbortSignal) {
  const { id } = await post<{ id: string }>("/api/rerun", value, signal)
  if (!signal.aborted) location.hash = runHref(id)
}
