import type { Priority } from "./index.ts"
import type { RetryWhen } from "../internal/orchestration/durable.ts"

/** Go durations in whole microseconds, e.g. "250us", "1.5s" or "1h30m". */
export type Duration = "0" | `${number}${"ns" | "us" | "µs" | "μs" | "ms" | "s" | "m" | "h"}${string}`

/** Scheduler wire units: millicores for CPU and bytes for memory and disk. */
export type Resources = { cpuMillis?: number, memory?: number, disk?: number }
export type Agent = {
  id: string
  os?: string
  arch?: string
  pool?: string
  labels?: readonly string[]
  handlers?: readonly string[]
  capacity?: Resources
  reserved?: Resources
  maxConcurrent?: number
  container?: boolean
  network?: boolean
  containerOnly?: boolean
}

export type Load = { frequency?: number, priority?: Priority, queue?: string, parallelism?: number }
export type Pool = { replicas?: number, extraReplicas?: number, slots?: number, capacity?: Resources }
export type Modification = {
  multiplier?: number
  resources?: Resources
  concurrency?: { group: string, limit: number }
  /** Omit maxDelayMs for the SDK cap (36,500 days); zero retries immediately. */
  retry?: { attempts: number, delayMs?: number, maxDelayMs?: number, exponential?: boolean, jitter?: boolean, when?: RetryWhen }
}

export type Fault = {
  type: "disconnect" | "crash" | "drain" | "latency" | "failure" | "timeout" | "outage" | "burst"
  /** For failure faults, inject a process exit instead of a handler failure. */
  exitCode?: number
  at?: Duration
  /** Omit to keep the fault active through the end of the window. */
  duration?: Duration
  agent?: string
  pool?: string
  label?: string
  step?: string
  pipeline?: string
  storage?: string
  service?: "coordinator" | "database" | "network"
  multiplier?: number
  probability?: number
}

export type Expectations = {
  p95Duration?: string
  maxBacklog?: number
  maxUnfinished?: number
  indeterminateRuns?: number
  failedRuns?: number
  recoveryTime?: string
  minThroughput?: number
}

export type Scenario = {
  name?: string
  baseline?: { history?: string, project?: string, pipeline?: string }
  duration?: Duration
  seed?: number
  iterations?: number
  frequency?: number
  workload?: Record<string, Load>
  fleet?: Record<string, Pool>
  remove?: readonly string[]
  add?: readonly Agent[]
  steps?: Record<string, Modification>
  queues?: Record<string, { weight?: number, maxConcurrentRuns?: number }>
  preempt?: boolean
  transferSpeed?: number
  faults?: readonly Fault[]
  sweep?: readonly number[]
  sensitivity?: boolean
  nMinusOne?: boolean
  expectations?: Expectations
}

/** Default-export a local capacity scenario. The CLI validates the resulting data. */
export function scenario(value: Scenario): Scenario {
  return value
}
