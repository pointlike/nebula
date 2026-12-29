import type { Identity } from "../catalog"
import type { Run } from "../model"

// Unix microseconds throughout. A measured zero must survive normalization.
export type Window = { from: number; to: number }
export const metrics = ["runs", "success", "duration", "execution", "firstPass", "queue", "cache", "median"] as const
export type MetricKey = typeof metrics[number]
export type Work = {
  executionUs: number; queueUs: number; retries: number; recoveries: number; preemptions: number
  signalWaitUs?: number; signalsReceived?: number; signalsTimedOut?: number
  cpuUs?: number; peakMemoryBytes?: number; readBytes?: number; writtenBytes?: number; throttledUs?: number
}
export type Stats = Work & {
  count: number; passed: number; failed: number; canceled: number; blocked: number
  p50Us?: number; p95Us?: number; p99Us?: number
  firstPassRate?: number; cacheHits?: number; cacheMisses?: number; p95QueueUs?: number
  retryTimeUs?: number; criticalRate?: number
}
export type Bucket = Window & Stats
export type Recent = Identity & Work & {
  id: string; startedAt: number; durationUs: number; status: string; revision: string
}
export type Sample = {
  id: string; startedAt: number; status: string; durationUs?: number
  peakMemoryBytes?: number; invocation?: number; calls?: number
}
export type Row = Identity & Stats & { name?: string; timed: number; samples: Sample[]; previous?: Stats }
type Cohort = {
  value: number; example: string
  samples: { id: string; startedAt: number; status: string; value: number }[]
}
export type Finding = Identity & {
  kind: "duration" | "improvement" | "failures" | "retries" | "queue" | "memory"
  name?: string; recent: Cohort; previous?: Cohort
  changes: { name: string; before: number; now: number; id: string; invocation?: number }[]
}
export type Overview = Window & {
  totals: Stats; previous?: Stats; series: Bucket[]; previousSeries?: Bucket[]
  pipelineCount: number; stepCount: number; pipelines: Row[]; steps: Row[]
  recent: Recent[]; findings: Finding[]
}
export type Page = "trends" | "compare" | "run" | "system"
export type View = {
  query: URLSearchParams; runs: Run[]; coordinator: boolean
  href: (change: Record<string, string>, page?: Page) => string
  compare: (first: string, second: string) => string
  analyze: (id: string, invocation?: number) => string
  narrow: (pipe: Identity) => string
}

export const scope = (p: Identity) => [p.project, p.pipeline].filter(Boolean).join("/") || "Local runs"
export const rate = (s: Stats) => s.passed + s.failed ? 100 * s.passed / (s.passed + s.failed) : undefined
export const firstPass = (s: Stats) => s.firstPassRate == null ? undefined : 100 * s.firstPassRate
export function cacheRate(s: Stats) {
  const { cacheHits, cacheMisses } = s
  if (cacheHits == null || cacheMisses == null || cacheHits + cacheMisses === 0) return
  return 100 * cacheHits / (cacheHits + cacheMisses)
}
