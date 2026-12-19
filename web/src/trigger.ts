import type { Identity } from "./catalog"

export const kinds = {
  cron: "Cron", interval: "Interval", webhook: "Webhook",
  github: "GitHub", gitlab: "GitLab", completion: "Pipeline completion",
  subscription: "Subscription",
}
export const events: Record<string, string> = {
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
  event?: string; repository?: string; branches?: string[]; tags?: string[]
  source?: string; input?: unknown; keepPayload?: boolean
}
export type Trigger = TriggerConfig & {
  id: string; version: number; owner: "code" | "dashboard"
  nextAt?: number; dynamic?: boolean; secretReady?: boolean; error?: string; stream?: string
}
export type SignalRoute = { name: string; pipeline: string; signal: string }
export type Source = {
  id: string; project: string; name: string; kind: "external" | "webhook"; version: number; paused: boolean
  secretEnv: string; secretReady: boolean; authentication: keyof typeof auth; provider?: string
  header?: string; prefix?: string; deliveryHeader?: string; eventHeader?: string; headers?: string[]; events?: string[]
  encoding?: "hex" | "base64"; timestampHeader?: string; toleranceSeconds?: number
  pending: number; pendingBytes: number; subscriptions: string[]; lastReceivedAt?: number
  signals?: Record<string, SignalRoute>
}
export type Delivery = {
  id: string; triggerId: string; version: number; receivedAt: number; scheduledAt?: number
  status: "pending" | "submitted" | "filtered" | "invalid"
  revision: string; run?: string; error?: string; key?: string; duplicates?: number; replayable?: boolean
}
export type TestResult = { status: "matched" | "filtered" | "invalid"; input?: unknown; error?: string }
export const scheduled = (kind: Kind) => kind === "cron" || kind === "interval"
export const hook = (kind: Kind) => kind === "webhook" || kind === "github" || kind === "gitlab"
export const editable = (t: Trigger | Source): t is Trigger & { owner: "dashboard" } =>
  "owner" in t && t.owner === "dashboard" && t.kind !== "subscription"
export const endpoint = (t: Trigger | Source, action: string) => `/api/${"pipeline" in t ? "triggers" : "sources"}/${encodeURIComponent(t.id)}/${action}`
